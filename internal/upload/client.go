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

var ErrJobMissing = errors.New("rclone remote job is no longer available")
var ErrInstanceChanged = errors.New("rclone restarted while the transfer was active")

func NewClient(cfg *config.UploadConfig) (*Client, error) {
	if cfg == nil || strings.TrimSpace(cfg.Password) == "" {
		return nil, errors.New("rclone password is not configured")
	}
	return &Client{url: cfg.RcloneURL, user: cfg.RcloneUser, password: cfg.Password}, nil
}

// TestRcloneConnection verifies rclone RC URL and Basic Auth credentials via core/version.
func TestRcloneConnection(ctx context.Context, rawURL, user, password string) (string, error) {
	if strings.TrimSpace(password) == "" {
		return "", errors.New("rclone password is required")
	}
	c := &Client{url: strings.TrimRight(strings.TrimSpace(rawURL), "/"), user: strings.TrimSpace(user), password: password}
	var out struct {
		Version string `json:"version"`
	}
	if err := c.call(ctx, "core/version", nil, &out); err != nil {
		return "", err
	}
	return out.Version, nil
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
	defer func() { _, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20)) }()
	if resp.StatusCode != http.StatusOK {
		if method == "job/status" {
			var failure struct {
				Error string `json:"error"`
			}
			if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&failure) == nil && failure.Error == "job not found" {
				return ErrJobMissing
			}
		}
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
	Bytes            int64    `json:"bytes"`
	Speed            float64  `json:"speed"`
	ETA              *float64 `json:"eta"`
	Checks           int64    `json:"checks"`
	Transfers        int64    `json:"transfers"`
	Listed           int64    `json:"listed"`
	ServerSideCopies int64    `json:"serverSideCopies"`
	ServerSideMoves  int64    `json:"serverSideMoves"`
}

func (p Progress) WorkDone() int64 {
	return p.Checks + p.Transfers + p.Listed + p.ServerSideCopies + p.ServerSideMoves
}

type JobStatus struct {
	Finished  bool   `json:"finished"`
	Success   bool   `json:"success"`
	Group     string `json:"group"`
	Error     string `json:"error"`
	ExecuteID string `json:"executeId"`
}

func (s JobStatus) ImmutableConflict() bool {
	return strings.Contains(strings.ToLower(s.Error), "immutable file modified")
}

// Keep file copies, moves and directory replication on the same verification
// policy even when the dedicated RC process has different global defaults.
func safeCopyOptions(options config.RcloneOptions, dryRun, immutable bool) map[string]any {
	result := map[string]any{}
	for key, value := range options {
		result[key] = value
	}
	if _, explicit := options["MultiThreadStreams"]; explicit {
		result["MultiThreadSet"] = true
	}
	for _, key := range []string{"IgnoreChecksum", "IgnoreErrors", "SizeOnly", "IgnoreSize", "IgnoreTimes", "IgnoreExisting", "NoCheckDest", "Inplace", "UpdateOlder", "ErrorOnNoTransfer"} {
		result[key] = false
	}
	result["CheckSum"] = true
	result["Immutable"] = immutable
	result["DryRun"] = dryRun
	result["CompareDest"] = []string{}
	result["CopyDest"] = []string{}
	return result
}

func (c *Client) Start(ctx context.Context, localDir, staged, remote, destination, group string, options config.RcloneOptions) (Job, error) {
	configOptions := safeCopyOptions(options, false, true)
	var job Job
	err := c.call(ctx, "operations/copyfile", map[string]any{
		"srcFs": map[string]string{"type": "local", "_root": localDir, "no_check_updated": "false"}, "srcRemote": staged, "dstFs": remote + ":", "dstRemote": destination,
		"_async": true, "_group": group,
		// Treat an existing mismatched destination as a conflict.
		"_config": configOptions,
	}, &job)
	if err != nil {
		return Job{}, err
	}
	if job.ID < 1 || job.ExecuteID == "" {
		return Job{}, errors.New("rclone returned an invalid job handle; use rclone 1.76 or newer")
	}
	return job, nil
}

func (c *Client) Status(ctx context.Context, job Job) (JobStatus, error) {
	var status JobStatus
	err := c.call(ctx, "job/status", map[string]any{"jobid": job.ID}, &status)
	if err == nil && job.ExecuteID != "" && job.ExecuteID != status.ExecuteID {
		err = ErrInstanceChanged
	}
	return status, err
}

func (c *Client) Running(ctx context.Context, group string) (Job, error) {
	return c.running(ctx, group, "")
}

// ExclusiveRunning prevents a lost cancellation from turning the single
// Sweeparr worker into overlapping remote tasks. Unrelated RC users are never
// stopped or claimed; production uses a dedicated RC instance per server.
func (c *Client) ExclusiveRunning(ctx context.Context, group, ownerPrefix string) (Job, error) {
	return c.running(ctx, group, ownerPrefix)
}

func (c *Client) running(ctx context.Context, group, ownerPrefix string) (Job, error) {
	var list struct {
		IDs       []int64 `json:"runningIds"`
		ExecuteID string  `json:"executeId"`
	}
	if err := c.call(ctx, "job/list", nil, &list); err != nil {
		return Job{}, err
	}
	if list.ExecuteID == "" || list.IDs == nil {
		return Job{}, errors.New("rclone returned an invalid job list; use rclone 1.76 or newer")
	}
	var found Job
	for _, id := range list.IDs {
		job := Job{ID: id, ExecuteID: list.ExecuteID}
		status, err := c.Status(ctx, job)
		if err != nil {
			return Job{}, err
		}
		if !status.Finished && status.Group == group {
			if found.ID != 0 {
				return Job{}, errors.New("multiple rclone jobs share this transfer group; stop duplicate jobs in rclone before retrying")
			}
			found = job
		}
		if !status.Finished && ownerPrefix != "" && strings.HasPrefix(status.Group, ownerPrefix) && status.Group != group {
			return Job{}, errors.New("another Sweeparr remote task is still running; wait for completion or stop it in rclone before retrying")
		}
	}
	return found, nil
}

func (c *Client) Progress(ctx context.Context, group string) (Progress, error) {
	var status Progress
	err := c.call(ctx, "core/stats", map[string]any{"group": group, "short": true}, &status)
	return status, err
}

func (c *Client) StopGroup(ctx context.Context, group string) error {
	if err := c.call(ctx, "job/stopgroup", map[string]any{"group": group}, nil); err != nil {
		return err
	}
	// stopgroup cancels the contexts; completion can still be in flight.
	for {
		job, err := c.Running(ctx, group)
		if err != nil {
			return err
		}
		if job.ID == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Bandwidth is process-wide in rclone, even for calls made with _config.
// Keep upload and download directions separate when applying stream tiers.
type Bandwidth struct {
	Tx int64 `json:"bytesPerSecondTx"`
	Rx int64 `json:"bytesPerSecondRx"`
}

func (c *Client) Bandwidth(ctx context.Context) (Bandwidth, error) {
	var current Bandwidth
	err := c.call(ctx, "core/bwlimit", nil, &current)
	return current, err
}

func (c *Client) SetBandwidth(ctx context.Context, bandwidth Bandwidth) error {
	format := func(value int64) string {
		if value <= 0 {
			return "off"
		}
		return fmt.Sprintf("%dB", value)
	}
	return c.call(ctx, "core/bwlimit", map[string]any{"rate": format(bandwidth.Tx) + ":" + format(bandwidth.Rx)}, nil)
}

// VerifyCopy checks the destination directly, never through the merged source mount.
func (c *Client) VerifyCopy(ctx context.Context, remote, destination string, size int64) error {
	var result struct {
		Item *struct {
			Size  int64
			IsDir bool
		}
	}
	if err := c.call(ctx, "operations/stat", map[string]any{"fs": remote + ":", "remote": destination, "opt": map[string]bool{"noMimeType": true, "noModTime": true}}, &result); err != nil {
		return fmt.Errorf("remote copy verification: %w", err)
	}
	if result.Item == nil || result.Item.IsDir || result.Item.Size != size {
		return errors.New("remote copy missing or different size, source retained")
	}
	return nil
}
