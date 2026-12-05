package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
)

type Client struct {
	url, user, password string
}

var integrationHTTP = &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

func NewClient(cfg *config.UploadConfig) (*Client, error) {
	password, err := clientSecret(cfg.RcloneSecretFile)
	if err != nil {
		return nil, err
	}
	return &Client{url: cfg.RcloneURL, user: cfg.RcloneUser, password: password}, nil
}

func (c *Client) call(ctx context.Context, method string, params map[string]any, out any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"/"+method, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid rclone request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(c.user, c.password)
	resp, err := integrationHTTP.Do(req)
	if err != nil {
		return errors.New("rclone is unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("rclone %s returned HTTP %d", method, resp.StatusCode)
	}
	if out != nil && json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out) != nil {
		return fmt.Errorf("invalid rclone %s response", method)
	}
	return nil
}

type Job struct {
	ID        int64  `json:"jobid"`
	ExecuteID string `json:"executeId"`
}

type Progress struct {
	Bytes int64    `json:"bytes"`
	Speed float64  `json:"speed"`
	ETA   *float64 `json:"eta"`
}

type JobStatus struct {
	Finished  bool   `json:"finished"`
	Success   bool   `json:"success"`
	Group     string `json:"group"`
	Error     string `json:"error"`
	ExecuteID string `json:"executeId"`
}

func (s JobStatus) QuotaExceeded() bool {
	detail := strings.ToLower(s.Error)
	return strings.Contains(detail, "ratelimitexceeded") ||
		strings.Contains(detail, "quotaexceeded") ||
		strings.Contains(detail, "upload limit")
}

func (c *Client) Start(ctx context.Context, localDir, staged, remote, destination, group string, options config.RcloneOptions) (Job, error) {
	configOptions := map[string]any{}
	for key, value := range options {
		configOptions[key] = value
	}
	configOptions["Immutable"] = true
	configOptions["CheckSum"] = true
	configOptions["LocalNoCheckUpdated"] = false
	var job Job
	err := c.call(ctx, "operations/copyfile", map[string]any{
		"srcFs": localDir, "srcRemote": staged, "dstFs": remote + ":", "dstRemote": destination,
		"_async": true, "_group": group,
		// Treat an existing mismatched destination as a conflict.
		"_config": configOptions,
	}, &job)
	if err != nil {
		return Job{}, err
	}
	if job.ID < 1 {
		return Job{}, errors.New("rclone returned an invalid job ID")
	}
	return job, nil
}

func (c *Client) Status(ctx context.Context, job Job) (JobStatus, error) {
	var status JobStatus
	err := c.call(ctx, "job/status", map[string]any{"jobid": job.ID}, &status)
	if err == nil && job.ExecuteID != "" && status.ExecuteID != "" && job.ExecuteID != status.ExecuteID {
		err = errors.New("rclone restarted while the transfer was active")
	}
	return status, err
}

func (c *Client) Running(ctx context.Context, group string) (Job, error) {
	var list struct {
		IDs       []int64 `json:"runningIds"`
		LegacyIDs []int64 `json:"running_ids"`
		ExecuteID string  `json:"executeId"`
	}
	if err := c.call(ctx, "job/list", nil, &list); err != nil {
		return Job{}, err
	}
	for _, id := range append(list.IDs, list.LegacyIDs...) {
		job := Job{ID: id, ExecuteID: list.ExecuteID}
		status, err := c.Status(ctx, job)
		if err == nil && !status.Finished && status.Group == group {
			return job, nil
		}
	}
	return Job{}, nil
}

func (c *Client) Progress(ctx context.Context, group string) (Progress, error) {
	var status Progress
	err := c.call(ctx, "core/stats", map[string]any{"group": group}, &status)
	return status, err
}

func (c *Client) StopGroup(ctx context.Context, group string) error {
	return c.call(ctx, "job/stopgroup", map[string]any{"group": group}, nil)
}

func (c *Client) Rate(ctx context.Context, limit int64) error {
	if limit == 0 {
		return c.call(ctx, "core/bwlimit", map[string]any{"rate": "off"}, nil)
	}
	return c.call(ctx, "core/bwlimit", map[string]any{"rate": fmt.Sprintf("%dk", limit)}, nil)
}
