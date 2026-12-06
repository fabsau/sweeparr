package engine

import (
	"encoding/json"
	"errors"
	"github.com/fabsau/sweeparr/internal/crypto"

	"github.com/fabsau/sweeparr/internal/config"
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
	MinAgeSeconds               int                        `json:"minimum_age_seconds"`
	MaxAttempts                 int                        `json:"max_attempts"`
	Hours                       *config.UploadHours        `json:"active_hours"`
	StreamLimits                []config.UploadRate        `json:"stream_limits"`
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
	if p.Password != "" {
		out.Password = p.Password
		out.RcloneSecretFile = ""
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
	out.MinAgeSeconds = p.MinAgeSeconds
	out.MaxAttempts = p.MaxAttempts
	out.Hours = p.Hours
	out.StreamLimits = p.StreamLimits
	if p.Mappings != nil {
		out.Mappings = p.Mappings
	}
	if p.Maintenance != nil {
		out.Maintenance = p.Maintenance
	}
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return &out, nil
}

func (w *ServerWorker) TransferSettings() *config.UploadConfig {
	cfg := w.getCfgSnapshot().Uploads
	if cfg == nil {
		return &config.UploadConfig{MaxAttempts: 3, MinAgeSeconds: 60, QuotaCooldownMinutes: 1440, AccountErrorCooldownMinutes: 60, RequestCooldownSeconds: 60}
	}
	out := *cfg
	out.Password = ""
	out.RcloneSecretFile = ""
	out.DownloadClients = append([]config.DownloadClient(nil), cfg.DownloadClients...)
	for i := range out.DownloadClients {
		out.DownloadClients[i].SecretFile = ""
	}
	return &out
}

func (w *ServerWorker) transferTuningKey() string { return "transfer_tuning:" + w.rec.ID }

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
	content, _ := json.Marshal(policy)
	encrypted, err := crypto.Encrypt(w.transferKey, string(content))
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
	if next.Enabled && !w.uploadStarted {
		if w.started {
			w.uploadStarted = true
			if w.demoMode {
				w.work.Go(w.simulateTransfers)
			} else {
				w.work.Go(w.uploadLoop)
				if len(next.DownloadClients) > 0 {
					w.work.Go(w.reconcileDownloadLimits)
				}
			}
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
	if next.Enabled {
		for _, server := range m.ListServers() {
			if server.ID == id {
				continue
			}
			other := m.GetWorker(server.ID).getCfgSnapshot().Uploads
			if other != nil && other.Enabled {
				endpoints := map[string]bool{other.RcloneURL: true}
				for _, client := range other.DownloadClients {
					endpoints[client.URL] = true
				}
				if endpoints[next.RcloneURL] {
					return errors.New("This control endpoint is already assigned to another server")
				}
				for _, client := range next.DownloadClients {
					if endpoints[client.URL] {
						return errors.New("This control endpoint is already assigned to another server")
					}
				}
			}
		}
	}
	return w.SetTransferTuning(policy)
}
