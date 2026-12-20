package mpg

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
)

// Job represents a job record from the Media Preview Generator API.
type Job struct {
	ID           string   `json:"id"`
	Status       string   `json:"status"`
	FilePath     string   `json:"file_path,omitempty"`
	FilePaths    []string `json:"file_paths,omitempty"`
	ServerID     string   `json:"server_id,omitempty"`
	Error        string   `json:"error,omitempty"`
	Message      string   `json:"message,omitempty"`
	RetryJobID   string   `json:"retry_job_id,omitempty"`
	NextRetryJob string   `json:"next_retry_job_id,omitempty"`
	ParentJobID  string   `json:"parent_job_id,omitempty"`
	Attempt      int      `json:"attempt,omitempty"`
	Progress     float64  `json:"progress,omitempty"`
	Paused       bool     `json:"paused,omitempty"`
}

func (j Job) NextJobID() string {
	if strings.TrimSpace(j.NextRetryJob) != "" {
		return strings.TrimSpace(j.NextRetryJob)
	}
	return strings.TrimSpace(j.RetryJobID)
}

func (j Job) NormalizedStatus() string {
	if j.Paused {
		return "paused"
	}
	return strings.ToLower(strings.TrimSpace(j.Status))
}

func (j Job) MatchesPath(target string) bool {
	if j.FilePath == target {
		return true
	}
	for _, p := range j.FilePaths {
		if p == target {
			return true
		}
	}
	return false
}

// ServerInfo summarizes a configured media server returned by GET /api/servers.
type ServerInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// Client talks to the Media Preview Generator REST API using Auth-Token auth.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func NewClient(baseURL, token string, sslVerify bool) *Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: !sslVerify},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       60 * time.Second,
	}
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		http: &http.Client{
			Transport: tr,
			Timeout:   30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *Client) sanitizeErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s", config.RedactSecret(err.Error(), c.token))
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any) (int, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, c.sanitizeErr(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return 0, c.sanitizeErr(err)
	}
	req.Header.Set("Auth-Token", c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, c.sanitizeErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return resp.StatusCode, fmt.Errorf("mpg HTTP %d: %s", resp.StatusCode, config.RedactSecret(strings.TrimSpace(string(b)), c.token))
	}
	if out != nil {
		data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return resp.StatusCode, c.sanitizeErr(err)
		}
		if len(bytes.TrimSpace(data)) == 0 {
			return resp.StatusCode, nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, c.sanitizeErr(err)
		}
	}
	return resp.StatusCode, nil
}

func parseJobsResponse(raw json.RawMessage) ([]Job, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []Job
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var env struct {
		Jobs []Job `json:"jobs"`
		Data []Job `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, err
	}
	if len(env.Jobs) > 0 {
		return env.Jobs, nil
	}
	return env.Data, nil
}

func parseServersResponse(raw json.RawMessage) ([]ServerInfo, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []ServerInfo
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var env struct {
		Servers []ServerInfo `json:"servers"`
		Data    []ServerInfo `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, err
	}
	if len(env.Servers) > 0 {
		return env.Servers, nil
	}
	return env.Data, nil
}

// TestConnection verifies Auth-Token access and checks that serverID exists on the MPG instance.
func (c *Client) TestConnection(ctx context.Context, serverID string) ([]ServerInfo, error) {
	var raw json.RawMessage
	if _, err := c.doJSON(ctx, http.MethodGet, "/api/servers", nil, &raw); err != nil {
		return nil, err
	}
	servers, err := parseServersResponse(raw)
	if err != nil {
		return nil, c.sanitizeErr(err)
	}
	if serverID != "" {
		found := false
		for _, s := range servers {
			if s.ID == serverID {
				found = true
				break
			}
		}
		if !found {
			return servers, fmt.Errorf("server_id %q not found on Media Preview Generator", serverID)
		}
	}
	return servers, nil
}

// ActiveJobs queries GET /api/jobs?status=active.
func (c *Client) ActiveJobs(ctx context.Context) ([]Job, error) {
	var raw json.RawMessage
	if _, err := c.doJSON(ctx, http.MethodGet, "/api/jobs?status=active", nil, &raw); err != nil {
		return nil, err
	}
	jobs, err := parseJobsResponse(raw)
	if err != nil {
		return nil, c.sanitizeErr(err)
	}
	return jobs, nil
}

// FindJobsByPath lists jobs and filters strictly to matching filePath and serverID.
func (c *Client) FindJobsByPath(ctx context.Context, filePath, serverID string) ([]Job, error) {
	var raw json.RawMessage
	if _, err := c.doJSON(ctx, http.MethodGet, "/api/jobs", nil, &raw); err != nil {
		return nil, err
	}
	jobs, err := parseJobsResponse(raw)
	if err != nil {
		return nil, c.sanitizeErr(err)
	}
	var out []Job
	for _, j := range jobs {
		if (serverID == "" || j.ServerID == "" || j.ServerID == serverID) && j.MatchesPath(filePath) {
			out = append(out, j)
		}
	}
	return out, nil
}

// SubmitManualJob submits a single verified local video file to POST /api/jobs/manual
// with force_regenerate set to false and an explicit server_id.
func (c *Client) SubmitManualJob(ctx context.Context, filePath, serverID string) (Job, error) {
	if strings.TrimSpace(filePath) == "" || strings.TrimSpace(serverID) == "" {
		return Job{}, fmt.Errorf("file_path and server_id are required")
	}
	payload := map[string]any{
		"file_paths":       []string{filePath},
		"force_regenerate": false,
		"server_id":        serverID,
	}
	var raw json.RawMessage
	if _, err := c.doJSON(ctx, http.MethodPost, "/api/jobs/manual", payload, &raw); err != nil {
		return Job{}, err
	}
	var job Job
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return job, nil
	}
	// Support either direct Job object or {"job": {...}} / {"job_id": "..."} / {"jobs": [...]}.
	var env struct {
		ID    string `json:"id"`
		JobID string `json:"job_id"`
		Job   *Job   `json:"job"`
		Jobs  []Job  `json:"jobs"`
	}
	if err := json.Unmarshal(trimmed, &env); err == nil {
		if env.Job != nil && env.Job.ID != "" {
			return *env.Job, nil
		}
		if len(env.Jobs) == 1 && env.Jobs[0].ID != "" {
			return env.Jobs[0], nil
		}
		if err := json.Unmarshal(trimmed, &job); err == nil && job.ID != "" {
			return job, nil
		}
		if env.JobID != "" {
			return Job{ID: env.JobID, Status: "pending", FilePath: filePath, ServerID: serverID}, nil
		}
	}
	if err := json.Unmarshal(trimmed, &job); err != nil {
		return Job{}, c.sanitizeErr(err)
	}
	return job, nil
}

// GetJob fetches a single job from GET /api/jobs/{id}.
func (c *Client) GetJob(ctx context.Context, jobID string) (Job, error) {
	var raw json.RawMessage
	if _, err := c.doJSON(ctx, http.MethodGet, "/api/jobs/"+url.PathEscape(jobID), nil, &raw); err != nil {
		return Job{}, err
	}
	var env struct {
		Job *Job `json:"job"`
	}
	if err := json.Unmarshal(raw, &env); err == nil && env.Job != nil && env.Job.ID != "" {
		return *env.Job, nil
	}
	var job Job
	if err := json.Unmarshal(raw, &job); err != nil {
		return Job{}, c.sanitizeErr(err)
	}
	return job, nil
}

// CancelJob cancels an owned job via POST /api/jobs/{id}/cancel.
func (c *Client) CancelJob(ctx context.Context, jobID string) error {
	_, err := c.doJSON(ctx, http.MethodPost, "/api/jobs/"+url.PathEscape(jobID)+"/cancel", nil, nil)
	return err
}
