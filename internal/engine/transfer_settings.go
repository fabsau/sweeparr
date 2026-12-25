package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/upload"
)

// TransferTuning holds administrator-managed transfer settings. Passwords are encrypted at rest.
type TransferTuning struct {
	Enabled                     *bool                      `json:"enabled,omitempty"`
	RcloneURL                   *string                    `json:"rclone_url,omitempty"`
	RcloneUser                  *string                    `json:"rclone_user,omitempty"`
	StagingDir                  *string                    `json:"staging_dir,omitempty"`
	Password                    string                     `json:"rclone_password,omitempty"`
	AccountErrorCooldownMinutes int                        `json:"account_error_cooldown_minutes"`
	RequestCooldownSeconds      int                        `json:"request_cooldown_seconds"`
	IgnoreLocalStreams          bool                       `json:"ignore_local_streams"`
	StallTimeoutSeconds         int                        `json:"stall_timeout_seconds"`
	QuotaCooldownMinutes        int                        `json:"quota_cooldown_minutes"`
	Mappings                    []config.UploadMapping     `json:"mappings"`
	Maintenance                 []config.UploadMaintenance `json:"maintenance"`
	DownloadClients             []config.DownloadClient    `json:"download_clients,omitempty"`
	StabilitySeconds            int                        `json:"stability_seconds"`
	WebhookOnly                 bool                       `json:"webhook_only"`
	MinAgeSeconds               int                        `json:"minimum_age_seconds"`
	MaxAttempts                 int                        `json:"max_attempts"`
	Hours                       *config.UploadHours        `json:"active_hours"`
	StreamLimits                []config.UploadRate        `json:"stream_limits"`
}

func mergeDownloadClientPasswords(prev []config.DownloadClient, next []config.DownloadClient) ([]config.DownloadClient, error) {
	prevByName := make(map[string]config.DownloadClient, len(prev))
	for _, c := range prev {
		prevByName[strings.ToLower(strings.TrimSpace(c.Name))] = c
	}
	out := make([]config.DownloadClient, 0, len(next))
	for _, c := range next {
		c.Name = strings.TrimSpace(c.Name)
		c.Kind = strings.ToLower(strings.TrimSpace(c.Kind))
		c.URL = strings.TrimSpace(c.URL)
		c.Username = strings.TrimSpace(c.Username)
		c.HasPassword = false
		if strings.TrimSpace(c.Password) == "" {
			if existing, ok := prevByName[strings.ToLower(c.Name)]; ok && existing.Password != "" {
				if !config.SameEndpointOrigin(existing.URL, c.URL) {
					return nil, errors.New("download client password must be re-entered when changing URL")
				}
				c.Password = existing.Password
			}
		}
		out = append(out, c)
	}
	return out, nil
}

func (p TransferTuning) apply(base *config.UploadConfig) (*config.UploadConfig, error) {
	if base == nil {
		base = &config.UploadConfig{}
	}
	if err := config.ValidateTransferLimits(p.MinAgeSeconds, p.MaxAttempts, p.Hours, p.StreamLimits); err != nil {
		return nil, err
	}
	var out config.UploadConfig
	raw, err := json.Marshal(base)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	out.Password = base.Password
	out.HasPassword = false
	out.DownloadClients = append([]config.DownloadClient(nil), base.DownloadClients...)

	if p.Password != "" {
		out.Password = p.Password
	} else if p.RcloneURL != nil && strings.TrimSpace(*p.RcloneURL) != "" && base.RcloneURL != "" && base.Password != "" {
		if !config.SameEndpointOrigin(base.RcloneURL, *p.RcloneURL) {
			return nil, errors.New("rclone password must be re-entered when changing rclone URL")
		}
	}
	if p.Enabled != nil {
		out.Enabled = *p.Enabled
	}
	if p.RcloneURL != nil {
		out.RcloneURL = *p.RcloneURL
	}
	if p.RcloneUser != nil {
		out.RcloneUser = *p.RcloneUser
	}
	if p.StagingDir != nil {
		out.StagingDir = *p.StagingDir
	}
	out.IgnoreLocalStreams = p.IgnoreLocalStreams
	out.StallTimeoutSeconds = p.StallTimeoutSeconds
	out.QuotaCooldownMinutes = p.QuotaCooldownMinutes
	out.AccountErrorCooldownMinutes = p.AccountErrorCooldownMinutes
	out.RequestCooldownSeconds = p.RequestCooldownSeconds
	out.StabilitySeconds = p.StabilitySeconds
	out.WebhookOnly = p.WebhookOnly
	out.MinAgeSeconds = p.MinAgeSeconds
	out.MaxAttempts = p.MaxAttempts
	out.Hours = p.Hours
	out.StreamLimits = slices.Clone(p.StreamLimits)
	if p.Mappings != nil {
		out.Mappings = p.Mappings
	}
	if p.Maintenance != nil {
		out.Maintenance = p.Maintenance
	}
	if p.DownloadClients != nil {
		merged, err := mergeDownloadClientPasswords(base.DownloadClients, p.DownloadClients)
		if err != nil {
			return nil, err
		}
		out.DownloadClients = merged
	}
	out.Mappings, out.Maintenance, out.DownloadClients = slices.Clone(out.Mappings), slices.Clone(out.Maintenance), slices.Clone(out.DownloadClients)
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return &out, nil
}

func defaultUploadConfig() *config.UploadConfig {
	return &config.UploadConfig{
		MaxAttempts:      3,
		StabilitySeconds: 30, MinAgeSeconds: 60,
		QuotaCooldownMinutes:        1440,
		AccountErrorCooldownMinutes: 60,
		RequestCooldownSeconds:      60,
	}
}

func redactDownloadClients(clients []config.DownloadClient) []config.DownloadClient {
	out := make([]config.DownloadClient, len(clients))
	for i, c := range clients {
		c.HasPassword = c.Password != ""
		c.Password = ""
		out[i] = c
	}
	return out
}

func (w *ServerWorker) TransferSettings() *config.UploadConfig {
	cfg := w.getCfgSnapshot().Uploads
	if cfg == nil {
		return defaultUploadConfig()
	}
	out := *cfg
	out.StabilitySeconds = cfg.StabilityWindow()
	out.HasPassword = cfg.Password != ""
	out.Password = ""
	out.DownloadClients = redactDownloadClients(cfg.DownloadClients)
	return &out
}

// DownloadClients returns configured download clients with passwords redacted.
func (w *ServerWorker) DownloadClients() []config.DownloadClient {
	cfg := w.getCfgSnapshot().Uploads
	if cfg == nil {
		return []config.DownloadClient{}
	}
	return redactDownloadClients(cfg.DownloadClients)
}

func (w *ServerWorker) transferTuningKey() string { return "transfer_tuning:" + w.rec.ID }

func uploadConfigToTuning(cfg *config.UploadConfig) TransferTuning {
	enabled := cfg.Enabled
	rcloneURL := cfg.RcloneURL
	rcloneUser := cfg.RcloneUser
	stagingDir := cfg.StagingDir
	return TransferTuning{
		Enabled:                     &enabled,
		RcloneURL:                   &rcloneURL,
		RcloneUser:                  &rcloneUser,
		StagingDir:                  &stagingDir,
		Password:                    cfg.Password,
		AccountErrorCooldownMinutes: cfg.AccountErrorCooldownMinutes,
		RequestCooldownSeconds:      cfg.RequestCooldownSeconds,
		IgnoreLocalStreams:          cfg.IgnoreLocalStreams,
		StallTimeoutSeconds:         cfg.StallTimeoutSeconds,
		QuotaCooldownMinutes:        cfg.QuotaCooldownMinutes,
		Mappings:                    cfg.Mappings,
		Maintenance:                 cfg.Maintenance,
		DownloadClients:             cfg.DownloadClients,
		StabilitySeconds:            cfg.StabilityWindow(), MinAgeSeconds: cfg.MinAgeSeconds, WebhookOnly: cfg.WebhookOnly,
		MaxAttempts:  cfg.MaxAttempts,
		Hours:        cfg.Hours,
		StreamLimits: cfg.StreamLimits,
	}
}

func (w *ServerWorker) SetTransferTuning(policy TransferTuning) error {
	w.mu.Lock()
	if w.ctx.Err() != nil {
		w.mu.Unlock()
		return errors.New("server is stopping")
	}
	next, err := policy.apply(w.cfg.Uploads)
	if err != nil {
		w.mu.Unlock()
		return err
	}
	previous := w.cfg.Uploads
	integrationChanged := previous != nil && (previous.Enabled != next.Enabled || previous.RcloneURL != next.RcloneURL || previous.RcloneUser != next.RcloneUser || previous.Password != next.Password || previous.StagingDir != next.StagingDir)
	if w.uploadActive != nil && integrationChanged {
		w.mu.Unlock()
		return errors.New("Wait for the active transfer to finish before changing transfer settings")
	}
	policy.Password = next.Password
	policy.DownloadClients = next.DownloadClients
	content, err := json.Marshal(policy)
	if err != nil {
		w.mu.Unlock()
		return err
	}
	encrypted, err := crypto.EncryptSecret(w.transferKey, crypto.DomainTransfers, "server:"+w.rec.ID+":transfer_tuning", string(content))
	if err != nil {
		w.mu.Unlock()
		return err
	}
	if err := w.db.SetAppSetting(w.transferTuningKey(), encrypted); err != nil {
		w.mu.Unlock()
		return errors.New("could not save transfer settings")
	}
	previousPools := configuredAccountPools(w.cfg.Uploads)
	w.cfg.Uploads = next
	w.accountVersion++
	if next.Enabled && w.started {
		if !w.uploadStarted {
			w.uploadStarted = true
			if w.demoMode {
				w.work.Go(w.simulateTransfers)
			} else {
				w.work.Go(w.uploadLoop)
			}
		}
		if !w.demoMode && !w.downloadLimitsStarted && len(next.DownloadClients) > 0 {
			w.downloadLimitsStarted = true
			w.work.Go(w.reconcileDownloadLimits)
		}
	}
	w.mu.Unlock()
	w.releaseImportOnlyUploads(next)
	pools := append(previousPools, configuredAccountPools(next)...)
	ids := make([]string, 0, len(pools))
	for _, pool := range pools {
		ids = append(ids, pool.ID)
	}
	if err := w.db.WakeTransferAccountPools(w.rec.ID, ids); err != nil {
		return errors.New("transfer settings saved but account waits could not be refreshed")
	}
	w.NotifyUploads()
	w.bumpVersion(true)
	return nil
}

// SetDownloadClients validates, encrypts, and persists download clients independently of whether Transfers is enabled.
func (w *ServerWorker) SetDownloadClients(clients []config.DownloadClient) error {
	w.mu.Lock()
	if w.ctx.Err() != nil {
		w.mu.Unlock()
		return errors.New("server is stopping")
	}
	base := w.cfg.Uploads
	var next config.UploadConfig
	if base != nil {
		next = *base
	} else {
		next = *defaultUploadConfig()
	}
	merged, err := mergeDownloadClientPasswords(next.DownloadClients, clients)
	if err != nil {
		w.mu.Unlock()
		return err
	}
	if err := config.ValidateDownloadClients(merged, next.RcloneURL); err != nil {
		w.mu.Unlock()
		return err
	}
	next.DownloadClients = merged
	stored := uploadConfigToTuning(&next)
	content, err := json.Marshal(stored)
	if err != nil {
		w.mu.Unlock()
		return err
	}
	encrypted, err := crypto.EncryptSecret(w.transferKey, crypto.DomainTransfers, "server:"+w.rec.ID+":transfer_tuning", string(content))
	if err != nil {
		w.mu.Unlock()
		return err
	}
	if err := w.db.SetAppSetting(w.transferTuningKey(), encrypted); err != nil {
		w.mu.Unlock()
		return errors.New("could not save download clients")
	}
	w.cfg.Uploads = &next
	if next.Enabled && !w.demoMode && !w.downloadLimitsStarted && len(next.DownloadClients) > 0 && w.started {
		w.downloadLimitsStarted = true
		w.work.Go(w.reconcileDownloadLimits)
	}
	w.mu.Unlock()
	w.db.AddEvent(w.rec.ID, "info", "config", "Download clients updated")
	w.bumpVersion(true)
	return nil
}

// TestRclone tests connectivity against a draft or saved rclone RC endpoint.
func (w *ServerWorker) TestRclone(ctx context.Context, rawURL, user, password string) (string, error) {
	cleanURL, err := config.ValidateIntegrationURL(rawURL)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(password) == "" {
		w.mu.RLock()
		cur := w.cfg.Uploads
		if cur != nil && cur.Password != "" {
			if !config.SameEndpointOrigin(cur.RcloneURL, cleanURL) {
				w.mu.RUnlock()
				return "", errors.New("rclone password must be re-entered when changing rclone URL")
			}
			password = cur.Password
		}
		w.mu.RUnlock()
	}
	password, err = config.ValidateSecretValue(password, "rclone password")
	if err != nil {
		return "", err
	}
	if w.demoMode {
		return "v1.69.0-demo", nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return upload.TestRcloneConnection(probeCtx, cleanURL, user, password)
}

// TestDownloadClient verifies connectivity against a draft or saved download client.
func (w *ServerWorker) TestDownloadClient(ctx context.Context, client config.DownloadClient) (int64, error) {
	client.Name = strings.TrimSpace(client.Name)
	client.Kind = strings.ToLower(strings.TrimSpace(client.Kind))
	cleanURL, err := config.ValidateIntegrationURL(client.URL)
	if err != nil {
		return 0, err
	}
	client.URL = cleanURL
	if strings.TrimSpace(client.Password) == "" {
		w.mu.RLock()
		cur := w.cfg.Uploads
		if cur != nil {
			for _, existing := range cur.DownloadClients {
				if strings.EqualFold(existing.Name, client.Name) && existing.Password != "" {
					if !config.SameEndpointOrigin(existing.URL, cleanURL) {
						w.mu.RUnlock()
						return 0, errors.New("download client password must be re-entered when changing URL")
					}
					client.Password = existing.Password
					break
				}
			}
		}
		w.mu.RUnlock()
	}
	if err := config.ValidateDownloadClients([]config.DownloadClient{client}, ""); err != nil {
		return 0, err
	}
	if w.demoMode {
		return 51200 * 1024, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return upload.TestDownloadClient(probeCtx, client)
}

func (w *ServerWorker) releaseImportOnlyUploads(cfg *config.UploadConfig) {
	if cfg == nil || !cfg.Enabled {
		return
	}
	for _, mapping := range cfg.Mappings {
		if mapping.AnalysisMode == "none" {
			if err := w.db.ReleaseImportOnlyUploads(w.rec.ID, mapping.Source); err != nil {
				w.db.AddEvent(w.rec.ID, "error", "upload", "Could not release import-only transfers")
			}
		}
	}
}

func (m *Manager) checkEndpointConflicts(id string, uploads *config.UploadConfig) error {
	if uploads == nil || !uploads.Enabled {
		return nil
	}
	for _, server := range m.ListServers() {
		if server.ID == id {
			continue
		}
		other := m.GetWorker(server.ID).getCfgSnapshot().Uploads
		if other != nil && other.Enabled {
			endpoints := map[string]bool{}
			if other.RcloneURL != "" {
				endpoints[other.RcloneURL] = true
			}
			for _, client := range other.DownloadClients {
				endpoints[client.URL] = true
			}
			if uploads.RcloneURL != "" && endpoints[uploads.RcloneURL] {
				return errors.New("This control endpoint is already assigned to another server")
			}
			for _, client := range uploads.DownloadClients {
				if endpoints[client.URL] {
					return errors.New("This control endpoint is already assigned to another server")
				}
			}
		}
	}
	return nil
}

// Serialize endpoint ownership checks with server creation and deletion.
func (m *Manager) SetTransferTuning(id string, policy TransferTuning) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if m.closed {
		return errors.New("server manager is stopping")
	}
	w := m.GetWorker(id)
	if w == nil {
		return errors.New("server not found")
	}
	next, err := policy.apply(w.getCfgSnapshot().Uploads)
	if err != nil {
		return err
	}
	if err := m.checkEndpointConflicts(id, next); err != nil {
		return err
	}
	return w.SetTransferTuning(policy)
}

// SetDownloadClients updates a server's download clients with cross-server endpoint ownership checks.
func (m *Manager) SetDownloadClients(id string, clients []config.DownloadClient) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if m.closed {
		return errors.New("server manager is stopping")
	}
	w := m.GetWorker(id)
	if w == nil {
		return errors.New("server not found")
	}
	cur := w.getCfgSnapshot().Uploads
	var next config.UploadConfig
	if cur != nil {
		next = *cur
	} else {
		next = *defaultUploadConfig()
	}
	merged, err := mergeDownloadClientPasswords(next.DownloadClients, clients)
	if err != nil {
		return err
	}
	if err := config.ValidateDownloadClients(merged, next.RcloneURL); err != nil {
		return err
	}
	next.DownloadClients = merged
	if err := m.checkEndpointConflicts(id, &next); err != nil {
		return err
	}
	return w.SetDownloadClients(clients)
}
