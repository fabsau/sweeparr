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

// flexString unmarshals JSON strings, numbers, or null into a Go string so
// integer or UUID job/server IDs both parse cleanly.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*f = ""
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		*f = flexString(str)
		return nil
	}
	*f = flexString(s)
	return nil
}

// Job represents a job record from the Media Preview Generator API.
type Job struct {
	ID               string     `json:"id"`
	RawID            flexString `json:"-"`
	JobID            flexString `json:"job_id,omitempty"`
	JobType          string     `json:"job_type,omitempty"`
	Status           string     `json:"status"`
	FilePath         string     `json:"file_path,omitempty"`
	FilePaths        []string   `json:"file_paths,omitempty"`
	ServerID         flexString `json:"server_id,omitempty"`
	Error            string     `json:"error,omitempty"`
	Message          string     `json:"message,omitempty"`
	Reason           string     `json:"reason,omitempty"`
	RetryJobID       flexString `json:"retry_job_id,omitempty"`
	NextRetryJob     flexString `json:"next_retry_job_id,omitempty"`
	ParentJobID      flexString `json:"parent_job_id,omitempty"`
	RetryNotBefore   string     `json:"retry_not_before,omitempty"`
	Attempt          int        `json:"attempt,omitempty"`
	Progress         float64    `json:"progress,omitempty"`
	Paused           bool       `json:"paused,omitempty"`
	PausedBySchedule bool       `json:"paused_by_schedule,omitempty"`
	AlreadyQueued    bool       `json:"already_queued,omitempty"`
}

func (j *Job) UnmarshalJSON(data []byte) error {
	type alias Job
	var raw struct {
		ID flexString `json:"id"`
		alias
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*j = Job(raw.alias)
	j.ID = strings.TrimSpace(string(raw.ID))
	if j.ID == "" {
		j.ID = strings.TrimSpace(string(j.JobID))
	}
	return nil
}

func (j Job) NextJobID() string {
	if s := strings.TrimSpace(string(j.NextRetryJob)); s != "" {
		return s
	}
	return strings.TrimSpace(string(j.RetryJobID))
}

func (j Job) NormalizedStatus() string {
	if j.Paused || j.PausedBySchedule {
		return "paused"
	}
	st := strings.ToLower(strings.TrimSpace(j.Status))
	if st == "pending" && strings.TrimSpace(j.RetryNotBefore) != "" {
		return "waiting_retry"
	}
	return st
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
	ID      string     `json:"id"`
	RawID   flexString `json:"-"`
	Name    string     `json:"name"`
	Type    string     `json:"type"`
	Enabled *bool      `json:"enabled,omitempty"`
}

func (s *ServerInfo) UnmarshalJSON(data []byte) error {
	type alias ServerInfo
	var raw struct {
		ID flexString `json:"id"`
		alias
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*s = ServerInfo(raw.alias)
	s.ID = strings.TrimSpace(string(raw.ID))
	return nil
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
		Jobs     []Job `json:"jobs"`
		Attempts []Job `json:"attempts"`
		Data     []Job `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, err
	}
	if len(env.Jobs) > 0 {
		return env.Jobs, nil
	}
	if len(env.Attempts) > 0 {
		return env.Attempts, nil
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

func (c *Client) parseSubmittedJob(raw json.RawMessage, filePaths []string, serverID string) (Job, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return Job{Status: "pending", FilePaths: filePaths, ServerID: flexString(serverID)}, nil
	}
	var env struct {
		ID            flexString `json:"id"`
		JobID         flexString `json:"job_id"`
		Status        string     `json:"status"`
		Reason        string     `json:"reason"`
		Error         string     `json:"error"`
		AlreadyQueued bool       `json:"already_queued"`
		Job           *Job       `json:"job"`
		Jobs          []Job      `json:"jobs"`
	}
	if err := json.Unmarshal(trimmed, &env); err == nil {
		if env.Job != nil && env.Job.ID != "" {
			return *env.Job, nil
		}
		if len(env.Jobs) == 1 && env.Jobs[0].ID != "" {
			return env.Jobs[0], nil
		}
		var job Job
		if err := json.Unmarshal(trimmed, &job); err == nil && job.ID != "" {
			return job, nil
		}
		if id := strings.TrimSpace(string(env.JobID)); id != "" {
			st := strings.TrimSpace(env.Status)
			if st == "" {
				st = "pending"
			}
			return Job{ID: id, Status: st, FilePaths: filePaths, ServerID: flexString(serverID), AlreadyQueued: env.AlreadyQueued}, nil
		}
		// Handle 200 OK declined responses such as {"job_id": null, "reason": "..."}.
		if reason := strings.TrimSpace(env.Reason); reason != "" {
			return Job{}, fmt.Errorf("mpg declined job: %s", config.RedactSecret(reason, c.token))
		}
		if msg := strings.TrimSpace(env.Error); msg != "" {
			return Job{}, fmt.Errorf("mpg rejected job: %s", config.RedactSecret(msg, c.token))
		}
	}
	var job Job
	if err := json.Unmarshal(trimmed, &job); err != nil {
		return Job{}, c.sanitizeErr(err)
	}
	return job, nil
}

// TestConnection verifies Auth-Token access, server_id existence, and job API reachability.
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
	if _, err := c.ActiveJobs(ctx); err != nil {
		return servers, fmt.Errorf("jobs API compatibility check failed: %w", err)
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
		sid := string(j.ServerID)
		if (serverID == "" || sid == "" || sid == serverID) && j.MatchesPath(filePath) {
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
	return c.parseSubmittedJob(raw, []string{filePath}, serverID)
}

// SubmitMarkerJob submits verified local video file path(s) to POST /api/markers/jobs
// for Intro & Credits detection with force=false and explicit server_id.
func (c *Client) SubmitMarkerJob(ctx context.Context, filePaths []string, serverID string) (Job, error) {
	clean, err := sanitizeFilePaths(filePaths, serverID)
	if err != nil {
		return Job{}, err
	}
	payload := map[string]any{
		"file_paths": clean,
		"force":      false,
		"server_id":  serverID,
	}
	var raw json.RawMessage
	if _, err := c.doJSON(ctx, http.MethodPost, "/api/markers/jobs", payload, &raw); err != nil {
		return Job{}, err
	}
	return c.parseSubmittedJob(raw, clean, serverID)
}

// SubmitLoudnessJob submits verified local video file path(s) to POST /api/loudness/jobs
// for Plex loudness analysis with explicit server_id.
func (c *Client) SubmitLoudnessJob(ctx context.Context, filePaths []string, serverID string) (Job, error) {
	clean, err := sanitizeFilePaths(filePaths, serverID)
	if err != nil {
		return Job{}, err
	}
	payload := map[string]any{
		"file_paths": clean,
		"server_id":  serverID,
	}
	var raw json.RawMessage
	if _, err := c.doJSON(ctx, http.MethodPost, "/api/loudness/jobs", payload, &raw); err != nil {
		return Job{}, err
	}
	return c.parseSubmittedJob(raw, clean, serverID)
}

func sanitizeFilePaths(filePaths []string, serverID string) ([]string, error) {
	if len(filePaths) == 0 || strings.TrimSpace(serverID) == "" {
		return nil, fmt.Errorf("file_paths and server_id are required")
	}
	clean := make([]string, 0, len(filePaths))
	for _, p := range filePaths {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	if len(clean) == 0 {
		return nil, fmt.Errorf("file_paths cannot be empty")
	}
	return clean, nil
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

// GetJobAttempts fetches retry attempts from GET /api/jobs/{id}/attempts.
func (c *Client) GetJobAttempts(ctx context.Context, jobID string) ([]Job, error) {
	var raw json.RawMessage
	if _, err := c.doJSON(ctx, http.MethodGet, "/api/jobs/"+url.PathEscape(jobID)+"/attempts", nil, &raw); err != nil {
		return nil, err
	}
	attempts, err := parseJobsResponse(raw)
	if err != nil {
		return nil, c.sanitizeErr(err)
	}
	return attempts, nil
}

// CancelJob cancels an owned job via POST /api/jobs/{id}/cancel.
func (c *Client) CancelJob(ctx context.Context, jobID string) error {
	_, err := c.doJSON(ctx, http.MethodPost, "/api/jobs/"+url.PathEscape(jobID)+"/cancel", nil, nil)
	return err
}
