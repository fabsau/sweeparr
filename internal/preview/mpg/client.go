package mpg

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
)

// HTTPStatusError records a non-2xx HTTP status returned by MPG so callers can
// distinguish definite 4xx client rejections from uncertain 5xx/transport errors.
type HTTPStatusError struct {
	StatusCode int
	Body       string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("mpg HTTP %d: %s", e.StatusCode, e.Body)
}

// ErrResponseDecode wraps JSON decoding errors on HTTP 2xx responses so callers
// know the server may have already accepted a mutating request (e.g. POST job)
// and must reconcile instead of blindly resubmitting.
var ErrResponseDecode = errors.New("mpg response decode error")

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

// JobProgress decodes either a legacy numeric percentage or the structured
// progress object returned by Media Preview Generator 5.x.
type JobProgress struct {
	Percent          float64 `json:"percent,omitempty"`
	CPUFallbackFiles int     `json:"cpu_fallback_files,omitempty"`
	Processed        int     `json:"processed,omitempty"`
	Total            int     `json:"total,omitempty"`
	Succeeded        int     `json:"succeeded,omitempty"`
	Failed           int     `json:"failed,omitempty"`
	Skipped          int     `json:"skipped,omitempty"`
}

func (p *JobProgress) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*p = JobProgress{}
		return nil
	}
	if trimmed[0] == '{' {
		type alias JobProgress
		var obj alias
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return err
		}
		*p = JobProgress(obj)
		return nil
	}
	var pct float64
	if err := json.Unmarshal(trimmed, &pct); err != nil {
		return err
	}
	*p = JobProgress{Percent: pct}
	return nil
}

// JobConfig holds nested job configuration fields returned by MPG 5.x
// (such as config.webhook_paths on manual preview jobs).
type JobConfig struct {
	WebhookPaths []string   `json:"webhook_paths,omitempty"`
	FilePaths    []string   `json:"file_paths,omitempty"`
	FilePath     string     `json:"file_path,omitempty"`
	ServerID     flexString `json:"server_id,omitempty"`
}

// JobFileServer represents per-server publication outcome inside a JobFile row.
type JobFileServer struct {
	ID     flexString `json:"id,omitempty"`
	Status string     `json:"status,omitempty"`
	Type   string     `json:"type,omitempty"`
	Error  string     `json:"error,omitempty"`
	Reason string     `json:"reason,omitempty"`
}

// JobFile represents an individual file outcome within an MPG job.
type JobFile struct {
	File        string          `json:"file,omitempty"`
	Path        string          `json:"path,omitempty"`
	FilePath    string          `json:"file_path,omitempty"`
	Status      string          `json:"status,omitempty"`
	Outcome     string          `json:"outcome,omitempty"`
	Error       string          `json:"error,omitempty"`
	Message     string          `json:"message,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	Worker      string          `json:"worker,omitempty"`
	Servers     []JobFileServer `json:"servers,omitempty"`
	CPUFallback bool            `json:"cpu_fallback,omitempty"`
}

func (f JobFile) EffectivePath() string {
	for _, p := range []string{f.File, f.FilePath, f.Path} {
		if s := strings.TrimSpace(p); s != "" {
			return s
		}
	}
	return ""
}

func (f JobFile) NormalizedStatus() string {
	st := strings.ToLower(strings.TrimSpace(f.Status))
	if st == "" {
		st = strings.ToLower(strings.TrimSpace(f.Outcome))
	}
	return st
}

func (f JobFile) FailureReason() string {
	for _, s := range []string{f.Error, f.Message, f.Reason} {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// EvaluateForServer classifies a JobFile outcome for a specific target serverID
// as "published", "existing_output", "excluded", "failed", or "unknown".
// Only an explicit positive publication record for the configured serverID
// returns "published"; free-text reasons or generic skips never count as publication.
func (f JobFile) EvaluateForServer(serverID string) (string, string) {
	st := f.NormalizedStatus()
	switch st {
	case "failed", "error", "cancelled", "rejected":
		detail := f.FailureReason()
		if detail == "" {
			detail = "file " + st
		}
		return "failed", detail
	}
	target := strings.TrimSpace(serverID)
	if len(f.Servers) > 0 {
		var matchedStates []string
		var matchedDetail string
		for _, srv := range f.Servers {
			if target == "" || strings.TrimSpace(string(srv.ID)) != target {
				continue
			}
			sst := strings.ToLower(strings.TrimSpace(srv.Status))
			srvDetail := strings.TrimSpace(srv.Error)
			if srvDetail == "" {
				srvDetail = strings.TrimSpace(srv.Reason)
			}
			if srvDetail == "" {
				srvDetail = f.FailureReason()
			}
			switch sst {
			case "published":
				matchedStates = append(matchedStates, "published")
				if matchedDetail == "" {
					matchedDetail = srvDetail
				}
			case "skipped_output_exists", "skipped_bif_exists", "already_exists", "exists":
				matchedStates = append(matchedStates, "existing_output")
				if matchedDetail == "" {
					matchedDetail = srvDetail
				}
			case "skipped", "excluded", "disabled":
				matchedStates = append(matchedStates, "excluded")
				if matchedDetail == "" {
					matchedDetail = srvDetail
				}
			case "failed", "error", "cancelled", "rejected":
				if srvDetail == "" {
					srvDetail = "server " + target + " " + sst
				}
				return "failed", srvDetail
			default:
				matchedStates = append(matchedStates, "unknown")
				if matchedDetail == "" {
					matchedDetail = fmt.Sprintf("server %s reported status %q", target, sst)
				}
			}
		}
		if len(matchedStates) == 0 {
			return "unknown", fmt.Sprintf("target server %q not present in MPG file outcome", target)
		}
		first := matchedStates[0]
		for _, ms := range matchedStates[1:] {
			if ms != first {
				return "unknown", fmt.Sprintf("conflicting MPG server outcomes for %q", target)
			}
		}
		return first, matchedDetail
	}
	switch st {
	case "skipped_bif_exists", "skipped_output_exists":
		return "existing_output", strings.TrimSpace(f.Reason)
	case "skipped", "excluded":
		return "excluded", strings.TrimSpace(f.Reason)
	case "generated":
		return "unknown", fmt.Sprintf("file generated without explicit publication record for server %q", target)
	default:
		return "unknown", fmt.Sprintf("unconfirmed file outcome %q", st)
	}
}

// Job represents a job record from the Media Preview Generator API.
type Job struct {
	ID               string      `json:"id"`
	RawID            flexString  `json:"-"`
	JobID            flexString  `json:"job_id,omitempty"`
	Kind             string      `json:"kind,omitempty"`
	JobType          string      `json:"job_type,omitempty"`
	Status           string      `json:"status"`
	FilePath         string      `json:"file_path,omitempty"`
	FilePaths        []string    `json:"file_paths,omitempty"`
	Config           *JobConfig  `json:"config,omitempty"`
	Files            []JobFile   `json:"files,omitempty"`
	ServerID         flexString  `json:"server_id,omitempty"`
	Error            string      `json:"error,omitempty"`
	Message          string      `json:"message,omitempty"`
	Reason           string      `json:"reason,omitempty"`
	RetryJobID       flexString  `json:"retry_job_id,omitempty"`
	NextRetryJob     flexString  `json:"next_retry_job_id,omitempty"`
	ParentJobID      flexString  `json:"parent_job_id,omitempty"`
	RetryNotBefore   string      `json:"retry_not_before,omitempty"`
	CreatedAt        string      `json:"created_at,omitempty"`
	StartedAt        string      `json:"started_at,omitempty"`
	CompletedAt      string      `json:"completed_at,omitempty"`
	UpdatedAt        string      `json:"updated_at,omitempty"`
	Attempt          int         `json:"attempt,omitempty"`
	Progress         JobProgress `json:"progress,omitempty"`
	Paused           bool        `json:"paused,omitempty"`
	PausedBySchedule bool        `json:"paused_by_schedule,omitempty"`
	AlreadyQueued    bool        `json:"already_queued,omitempty"`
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

func (j Job) EffectiveServerID() string {
	if s := strings.TrimSpace(string(j.ServerID)); s != "" {
		return s
	}
	if j.Config != nil {
		return strings.TrimSpace(string(j.Config.ServerID))
	}
	return ""
}

func (j Job) EffectiveKind() string {
	if k := strings.ToLower(strings.TrimSpace(j.Kind)); k != "" {
		return k
	}
	return strings.ToLower(strings.TrimSpace(j.JobType))
}

func (j Job) MatchesCapability(capability string) bool {
	capName := strings.ToLower(strings.TrimSpace(capability))
	if capName == "" {
		return true
	}
	k := j.EffectiveKind()
	if k == "" {
		return false
	}
	switch capName {
	case "previews":
		return k == "previews" || k == "preview" || k == "manual" || k == "bif" || k == "video_previews"
	case "intro", "credits":
		return k == "markers" || k == "marker" || k == "intro" || k == "credits"
	case "loudness":
		return k == "loudness" || k == "audio_loudness"
	default:
		return k == capName
	}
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

func (j Job) IsTerminal() bool {
	switch j.NormalizedStatus() {
	case "completed", "completed_with_warnings", "complete", "done", "succeeded", "failed", "cancelled":
		return true
	default:
		return false
	}
}

func (j Job) AllPaths() []string {
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	add(j.FilePath)
	for _, p := range j.FilePaths {
		add(p)
	}
	if j.Config != nil {
		add(j.Config.FilePath)
		for _, p := range j.Config.FilePaths {
			add(p)
		}
		for _, p := range j.Config.WebhookPaths {
			add(p)
		}
	}
	for _, f := range j.Files {
		add(f.EffectivePath())
	}
	return out
}

func samePath(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	return a == b || filepath.Clean(a) == filepath.Clean(b)
}

func (j Job) MatchesPath(target string) bool {
	for _, p := range j.AllPaths() {
		if samePath(p, target) {
			return true
		}
	}
	return false
}

func parseMPGTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// Timestamp returns the earliest known creation/start timestamp for window matching,
// falling back to updated/completed timestamps when earlier ones are omitted.
func (j Job) Timestamp() (time.Time, bool) {
	for _, raw := range []string{j.CreatedAt, j.StartedAt, j.UpdatedAt, j.CompletedAt} {
		if t, ok := parseMPGTime(raw); ok {
			return t, true
		}
	}
	return time.Time{}, false
}

// JobMatchFilter constrains lost-response job recovery strictly to the exact
// server, file path, operation capability, and submission time window.
type JobMatchFilter struct {
	FilePath   string
	ServerID   string
	Capability string
	NotBefore  time.Time
	NotAfter   time.Time
}

// ServerInfo summarizes a configured media server returned by GET /api/servers.
type ServerInfo struct {
	ID                    string     `json:"id"`
	RawID                 flexString `json:"-"`
	Name                  string     `json:"name"`
	Type                  string     `json:"type"`
	Enabled               *bool      `json:"enabled,omitempty"`
	PreviewsEnabled       *bool      `json:"previews_enabled,omitempty"`
	MarkersEnabled        *bool      `json:"markers_enabled,omitempty"`
	LoudnessEnabled       *bool      `json:"loudness_enabled,omitempty"`
	HasPlexDB             *bool      `json:"has_plex_db,omitempty"`
	PlexDBPath            string     `json:"plex_db_path,omitempty"`
	Capabilities          []string   `json:"capabilities,omitempty"`
	SupportedCapabilities []string   `json:"supported_capabilities,omitempty"`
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
	s.SupportedCapabilities = s.ComputeSupportedCapabilities()
	return nil
}

// ComputeSupportedCapabilities derives the Sweeparr capabilities supported by
// this MPG server. Video previews are supported by default; markers (intro/credits)
// and loudness require explicit server support (e.g. Plex DB mount / feature flags).
func (s ServerInfo) ComputeSupportedCapabilities() []string {
	if s.Enabled != nil && !*s.Enabled {
		return nil
	}
	caps := make([]string, 0, 4)
	add := func(c string) {
		if !slices.Contains(caps, c) {
			caps = append(caps, c)
		}
	}
	if s.PreviewsEnabled == nil || *s.PreviewsEnabled {
		add("previews")
	}
	hasDB := (s.HasPlexDB != nil && *s.HasPlexDB) || strings.TrimSpace(s.PlexDBPath) != ""
	for _, rawCap := range s.Capabilities {
		switch strings.ToLower(strings.TrimSpace(rawCap)) {
		case "previews", "preview", "bif":
			add("previews")
		case "markers", "marker":
			add("intro")
			add("credits")
		case "intro", "intros":
			add("intro")
		case "credits":
			add("credits")
		case "loudness":
			add("loudness")
		}
	}
	if s.MarkersEnabled != nil && *s.MarkersEnabled {
		add("intro")
		add("credits")
	}
	if s.LoudnessEnabled != nil && *s.LoudnessEnabled {
		add("loudness")
	}
	// If Plex DB is explicitly configured and no explicit false flags were set,
	// keep markers/loudness only when explicitly advertised or enabled.
	if hasDB && s.MarkersEnabled == nil && s.LoudnessEnabled == nil && len(s.Capabilities) == 0 {
		add("intro")
		add("credits")
		add("loudness")
	}
	return caps
}

// Client talks to the Media Preview Generator REST API using X-Auth-Token auth.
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
	redacted := config.RedactSecret(err.Error(), c.token)
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("%w: %s", io.ErrUnexpectedEOF, redacted)
	case errors.Is(err, io.EOF):
		return fmt.Errorf("%w: %s", io.EOF, redacted)
	default:
		return fmt.Errorf("%s", redacted)
	}
}

func (c *Client) wrapDecodeErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrResponseDecode, config.RedactSecret(err.Error(), c.token))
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
	req.Header.Set("X-Auth-Token", c.token)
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
		return resp.StatusCode, &HTTPStatusError{StatusCode: resp.StatusCode, Body: config.RedactSecret(strings.TrimSpace(string(b)), c.token)}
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
			return resp.StatusCode, c.wrapDecodeErr(err)
		}
	}
	return resp.StatusCode, nil
}

type jobsPage struct {
	Jobs       []Job
	Page       int
	TotalPages int
	Total      int
	HasMore    bool
	NextPage   int
}

func parseJobsPage(raw json.RawMessage) (jobsPage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return jobsPage{}, nil
	}
	if trimmed[0] == '[' {
		var list []Job
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return jobsPage{}, err
		}
		return jobsPage{Jobs: list}, nil
	}
	var env struct {
		Jobs       []Job `json:"jobs"`
		Attempts   []Job `json:"attempts"`
		Data       []Job `json:"data"`
		Page       int   `json:"page"`
		Pages      int   `json:"pages"`
		TotalPages int   `json:"total_pages"`
		Total      int   `json:"total"`
		HasMore    bool  `json:"has_more"`
		NextPage   int   `json:"next_page"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return jobsPage{}, err
	}
	list := env.Data
	if len(env.Jobs) > 0 {
		list = env.Jobs
	} else if len(env.Attempts) > 0 {
		list = env.Attempts
	}
	tp := env.TotalPages
	if tp == 0 {
		tp = env.Pages
	}
	return jobsPage{
		Jobs:       list,
		Page:       env.Page,
		TotalPages: tp,
		Total:      env.Total,
		HasMore:    env.HasMore,
		NextPage:   env.NextPage,
	}, nil
}

func parseJobsResponse(raw json.RawMessage) ([]Job, error) {
	p, err := parseJobsPage(raw)
	if err != nil {
		return nil, err
	}
	return p.Jobs, nil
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
		return Job{}, c.wrapDecodeErr(err)
	}
	if job.ID == "" {
		return Job{}, c.wrapDecodeErr(errors.New("submitted job response missing job id"))
	}
	return job, nil
}

// TestConnection verifies X-Auth-Token access, server_id existence, and job API reachability.
// It always exercises authenticated endpoints rather than an unauthenticated health check.
func (c *Client) TestConnection(ctx context.Context, serverID string) ([]ServerInfo, error) {
	var raw json.RawMessage
	if _, err := c.doJSON(ctx, http.MethodGet, "/api/servers", nil, &raw); err != nil {
		return nil, err
	}
	servers, err := parseServersResponse(raw)
	if err != nil {
		return nil, c.wrapDecodeErr(err)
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
		return nil, c.wrapDecodeErr(err)
	}
	return jobs, nil
}

// GetJobFiles fetches per-file outcomes from GET /api/jobs/{id}/files.
func (c *Client) GetJobFiles(ctx context.Context, jobID string) ([]JobFile, error) {
	var raw json.RawMessage
	if _, err := c.doJSON(ctx, http.MethodGet, "/api/jobs/"+url.PathEscape(jobID)+"/files", nil, &raw); err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []JobFile
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, c.wrapDecodeErr(err)
		}
		return list, nil
	}
	var env struct {
		Files []JobFile `json:"files"`
		Items []JobFile `json:"items"`
		Data  []JobFile `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, c.wrapDecodeErr(err)
	}
	if len(env.Files) > 0 {
		return env.Files, nil
	}
	if len(env.Items) > 0 {
		return env.Items, nil
	}
	return env.Data, nil
}

// FindJobsByPath lists jobs across pages and filters strictly to matching
// filePath and serverID. Use FindMatchingJobs when capability and time window
// constraints are available.
func (c *Client) FindJobsByPath(ctx context.Context, filePath, serverID string) ([]Job, error) {
	return c.FindMatchingJobs(ctx, JobMatchFilter{
		FilePath: filePath,
		ServerID: serverID,
	})
}

// FindMatchingJobs searches paginated GET /api/jobs results and returns only
// jobs matching exact server_id, capability kind, time window, and file path
// (including config.webhook_paths and GET /api/jobs/{id}/files fallback).
func (c *Client) FindMatchingJobs(ctx context.Context, filter JobMatchFilter) ([]Job, error) {
	const (
		pageSize = 50
		maxPages = 20
	)
	targetServer := strings.TrimSpace(filter.ServerID)
	targetPath := strings.TrimSpace(filter.FilePath)
	if targetPath == "" || targetServer == "" {
		return nil, fmt.Errorf("file_path and server_id are required for job lookup")
	}

	var out []Job
	seenIDs := map[string]bool{}
	for page := 1; page <= maxPages; page++ {
		endpoint := fmt.Sprintf("/api/jobs?page=%d&limit=%d", page, pageSize)
		var raw json.RawMessage
		if _, err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &raw); err != nil {
			return nil, err
		}
		pg, err := parseJobsPage(raw)
		if err != nil {
			return nil, c.wrapDecodeErr(err)
		}
		newCount := 0
		for _, j := range pg.Jobs {
			if j.ID != "" {
				if seenIDs[j.ID] {
					continue
				}
				seenIDs[j.ID] = true
			}
			newCount++
			if j.EffectiveServerID() != targetServer {
				continue
			}
			if filter.Capability != "" && !j.MatchesCapability(filter.Capability) {
				continue
			}
			if !filter.NotBefore.IsZero() || !filter.NotAfter.IsZero() {
				if ts, ok := j.Timestamp(); ok {
					if !filter.NotBefore.IsZero() && ts.Before(filter.NotBefore) {
						continue
					}
					if !filter.NotAfter.IsZero() && ts.After(filter.NotAfter) {
						continue
					}
				}
			}
			if j.MatchesPath(targetPath) {
				out = append(out, j)
				continue
			}
			// If the list summary omitted inline paths, check the job file-list endpoint.
			if len(j.AllPaths()) == 0 && j.ID != "" {
				files, fErr := c.GetJobFiles(ctx, j.ID)
				if fErr == nil && len(files) > 0 {
					j.Files = files
					if j.MatchesPath(targetPath) {
						out = append(out, j)
					}
				}
			}
		}

		// Stop paginating when the server signals no more pages or repeats identical results.
		if len(pg.Jobs) == 0 || newCount == 0 {
			break
		}
		if pg.NextPage > page {
			page = pg.NextPage - 1
			continue
		}
		if pg.HasMore {
			continue
		}
		if pg.TotalPages > 0 {
			if page >= pg.TotalPages {
				break
			}
			continue
		}
		if pg.Total > 0 {
			if len(seenIDs) >= pg.Total {
				break
			}
			continue
		}
		if len(pg.Jobs) < pageSize {
			break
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
		return Job{}, c.wrapDecodeErr(err)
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
		return nil, c.wrapDecodeErr(err)
	}
	return attempts, nil
}

// CancelJob cancels an owned job via POST /api/jobs/{id}/cancel.
func (c *Client) CancelJob(ctx context.Context, jobID string) error {
	_, err := c.doJSON(ctx, http.MethodPost, "/api/jobs/"+url.PathEscape(jobID)+"/cancel", nil, nil)
	return err
}
