package engine

import (
	"encoding/json"
	"errors"

	"github.com/fabsau/sweeparr/internal/config"
)

// TransferTuning holds editable transfer policies. Integration endpoints and
// credential-file paths remain deployment-owned.
type TransferTuning struct {
	AccountErrorCooldownMinutes int                        `json:"account_error_cooldown_minutes"`
	RequestCooldownSeconds      int                        `json:"request_cooldown_seconds"`
	IgnoreLocalStreams          bool                       `json:"ignore_local_streams"`
	StallTimeoutSeconds         int                        `json:"stall_timeout_seconds"`
	QuotaCooldownMinutes        int                        `json:"quota_cooldown_minutes"`
	Mappings                    []config.UploadMapping     `json:"mappings,omitempty"`
	Maintenance                 []config.UploadMaintenance `json:"maintenance,omitempty"`
	MinAgeSeconds               int                        `json:"minimum_age_seconds"`
	MaxAttempts                 int                        `json:"max_attempts"`
	Hours                       *config.UploadHours        `json:"active_hours"`
	StreamLimits                []config.UploadRate        `json:"stream_limits"`
}

func (p TransferTuning) apply(base *config.UploadConfig) (*config.UploadConfig, error) {
	if base == nil || !base.Enabled {
		return nil, errors.New("transfer settings require an enabled deployment configuration")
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
		return nil
	}
	out := *cfg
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
	content, _ := json.Marshal(policy)
	if err := w.db.SetAppSetting(w.transferTuningKey(), string(content)); err != nil {
		w.mu.Unlock()
		return errors.New("could not save transfer settings")
	}
	previousPools := configuredAccountPools(w.cfg.Uploads)
	w.cfg.Uploads = next
	w.accountVersion++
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
