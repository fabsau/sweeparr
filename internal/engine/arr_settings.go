package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/arr"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
)

// ArrInstanceStatus summarizes connectivity and version of a configured Sonarr/Radarr instance.
type ArrInstanceStatus struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Library   string `json:"library"`
	Enabled   bool   `json:"enabled"`
	Connected bool   `json:"connected"`
	Version   string `json:"version"`
	Error     string `json:"error,omitempty"`
}

// ArrStateSummary is embedded in ServerStatus for live SSE updates and overview panels.
type ArrStateSummary struct {
	Enabled           bool                `json:"enabled"`
	Paused            bool                `json:"paused"`
	Demo              bool                `json:"demo,omitempty"`
	Syncing           bool                `json:"syncing"`
	Hunting           bool                `json:"hunting"`
	Cleaning          bool                `json:"cleaning"`
	HunterEnabled     bool                `json:"hunter_enabled"`
	CleanerEnabled    bool                `json:"cleaner_enabled"`
	LastSyncAt        int64               `json:"last_sync_at"`
	LastHuntMissingAt int64               `json:"last_hunt_missing_at"`
	LastHuntCutoffAt  int64               `json:"last_hunt_cutoff_at"`
	LastCleanerAt     int64               `json:"last_cleaner_at"`
	LastError         string              `json:"last_error,omitempty"`
	Counts            db.ArrCounts        `json:"counts"`
	Instances         []ArrInstanceStatus `json:"instances"`
}

func (w *ServerWorker) arrSettingsKey() string { return "arr_settings:" + w.rec.ID }
func arrPauseKey(serverID string) string       { return "arr_paused:" + serverID }

func cloneArrConfig(src *config.ArrConfig) config.ArrConfig {
	if src == nil {
		return config.DefaultArrConfig()
	}
	cp := *src
	cp.Instances = make([]config.ArrInstance, len(src.Instances))
	for i, inst := range src.Instances {
		inst.PathMappings = append([]config.PathMapping(nil), inst.PathMappings...)
		cp.Instances[i] = inst
	}
	cp.Cleaner.IgnorePatterns = append([]string(nil), src.Cleaner.IgnorePatterns...)
	return cp
}

// ArrSettings returns the server's Arr configuration with API keys redacted.
func (w *ServerWorker) ArrSettings() config.ArrConfig {
	w.mu.RLock()
	cfg := cloneArrConfig(w.cfg.Arr)
	w.mu.RUnlock()
	for i := range cfg.Instances {
		cfg.Instances[i].HasAPIKey = cfg.Instances[i].APIKey != ""
		cfg.Instances[i].APIKey = ""
	}
	return cfg
}

// SetArrSettings validates, encrypts, persists, and activates updated Sonarr/Radarr settings.
func (w *ServerWorker) SetArrSettings(next config.ArrConfig) error {
	w.mu.Lock()
	if w.ctx.Err() != nil {
		w.mu.Unlock()
		return errors.New("server is stopping")
	}
	// Preserve previously saved API keys for existing instances when omitted,
	// unless the instance scheme/host/port changed (URL-change secret guard).
	prevByName := map[string]config.ArrInstance{}
	if w.cfg.Arr != nil {
		for _, inst := range w.cfg.Arr.Instances {
			prevByName[strings.ToLower(inst.Name)] = inst
		}
	}
	for i := range next.Instances {
		inst := &next.Instances[i]
		if strings.TrimSpace(inst.APIKey) == "" {
			if prev, ok := prevByName[strings.ToLower(strings.TrimSpace(inst.Name))]; ok && prev.APIKey != "" {
				if !config.SameEndpointOrigin(prev.URL, inst.URL) {
					w.mu.Unlock()
					return errors.New("API key must be re-entered when changing instance URL")
				}
				inst.APIKey = prev.APIKey
			}
		}
	}
	if err := next.Validate(); err != nil {
		w.mu.Unlock()
		return err
	}
	payload, err := json.Marshal(next)
	if err != nil {
		w.mu.Unlock()
		return err
	}
	encrypted, err := crypto.EncryptSecret(w.transferKey, crypto.DomainArr, "server:"+w.rec.ID+":arr_settings", string(payload))
	if err != nil {
		w.mu.Unlock()
		return err
	}
	if err := w.db.SetAppSetting(w.arrSettingsKey(), encrypted); err != nil {
		w.mu.Unlock()
		return errors.New("could not save Arr settings")
	}
	w.cfg.Arr = &next
	activeNames := make([]string, 0, len(next.Instances))
	for _, inst := range next.Instances {
		activeNames = append(activeNames, inst.Name)
	}
	if next.Enabled && !w.arrOrchStarted && w.started {
		w.arrOrchStarted = true
		w.work.Go(w.arrOrchestratorLoop)
	}
	w.mu.Unlock()

	_ = w.db.PruneRemovedArrInstances(w.rec.ID, activeNames)
	w.db.AddEvent(w.rec.ID, "info", "arr", "Arr automation settings updated")
	w.wakeArrOrch()
	w.bumpVersion(true)
	return nil
}

// PauseArr toggles pause state for automated Arr hunting & queue cleaning.
func (w *ServerWorker) PauseArr(paused bool) error {
	val := "false"
	if paused {
		val = "true"
	}
	if err := w.db.SetAppSetting(arrPauseKey(w.rec.ID), val); err != nil {
		return err
	}
	w.mu.Lock()
	w.arrPaused = paused
	w.mu.Unlock()
	if paused {
		w.db.AddEvent(w.rec.ID, "info", "arr", "Arr automation paused")
	} else {
		w.db.AddEvent(w.rec.ID, "info", "arr", "Arr automation resumed")
	}
	w.wakeArrOrch()
	w.bumpVersion(false)
	return nil
}

// TestArrInstance tests connectivity against a draft or saved Sonarr/Radarr instance.
func (w *ServerWorker) TestArrInstance(ctx context.Context, inst config.ArrInstance) (arr.SystemStatus, error) {
	inst.Kind = strings.ToLower(strings.TrimSpace(inst.Kind))
	if inst.Kind != "sonarr" && inst.Kind != "radarr" {
		return arr.SystemStatus{}, errors.New("instance kind must be sonarr or radarr")
	}
	var err error
	inst.URL, err = config.ValidateIntegrationURL(inst.URL)
	if err != nil {
		return arr.SystemStatus{}, err
	}
	if strings.TrimSpace(inst.APIKey) == "" {
		var urlChanged bool
		w.mu.RLock()
		if w.cfg.Arr != nil {
			for _, existing := range w.cfg.Arr.Instances {
				if strings.EqualFold(existing.Name, strings.TrimSpace(inst.Name)) && existing.APIKey != "" {
					if !config.SameEndpointOrigin(existing.URL, inst.URL) {
						urlChanged = true
					} else {
						inst.APIKey = existing.APIKey
					}
					break
				}
			}
		}
		w.mu.RUnlock()
		if urlChanged {
			return arr.SystemStatus{}, errors.New("API key must be re-entered when changing instance URL")
		}
	}
	if w.demoMode {
		app := "Radarr"
		ver := "5.14.0-demo"
		if inst.Kind == "sonarr" {
			app = "Sonarr"
			ver = "4.0.11-demo"
		}
		return arr.SystemStatus{AppName: app, InstanceName: inst.Name, Version: ver}, nil
	}
	key, err := inst.ResolveAPIKey()
	if err != nil {
		return arr.SystemStatus{}, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	st, err := arr.NewClient(inst.Kind, inst.URL, key, inst.SSLVerify).SystemStatus(probeCtx)
	if err != nil {
		kind := inst.Kind
		if len(kind) > 0 {
			kind = strings.ToUpper(kind[:1]) + kind[1:]
		}
		return arr.SystemStatus{}, fmt.Errorf("%s connection failed: check URL, API key, and TLS settings", kind)
	}
	return st, nil
}

// ArrState returns the live Arr automation summary for status/SSE payloads.
func (w *ServerWorker) ArrState() *ArrStateSummary {
	w.mu.RLock()
	cfg := w.cfg.Arr
	paused := w.arrPaused
	demo := w.demoMode
	syncing := w.arrSyncing
	hunting := w.arrHunting
	cleaning := w.arrCleaning
	lastSync := w.arrLastSyncAt
	lastMissing := w.arrLastHuntMissingAt
	lastCutoff := w.arrLastHuntCutoffAt
	lastCleaner := w.arrLastCleanerAt
	lastErr := w.arrLastError
	instStates := make(map[string]ArrInstanceStatus, len(w.arrInstStatus))
	for k, v := range w.arrInstStatus {
		instStates[k] = v
	}
	w.mu.RUnlock()

	if cfg == nil && !demo {
		return nil
	}
	enabled := cfg != nil && cfg.Enabled
	hunterEnabled := cfg != nil && cfg.Hunter.Enabled
	cleanerEnabled := cfg != nil && cfg.Cleaner.Enabled
	instances := make([]ArrInstanceStatus, 0)
	if cfg != nil {
		for _, inst := range cfg.Instances {
			st, ok := instStates[inst.Name]
			if !ok {
				st = ArrInstanceStatus{
					Name:    inst.Name,
					Kind:    inst.Kind,
					Library: inst.Library,
					Enabled: inst.Enabled,
				}
			} else {
				st.Enabled = inst.Enabled
				st.Library = inst.Library
			}
			instances = append(instances, st)
		}
	}
	return &ArrStateSummary{
		Enabled:           enabled,
		Paused:            paused,
		Demo:              demo,
		Syncing:           syncing,
		Hunting:           hunting,
		Cleaning:          cleaning,
		HunterEnabled:     hunterEnabled,
		CleanerEnabled:    cleanerEnabled,
		LastSyncAt:        lastSync,
		LastHuntMissingAt: lastMissing,
		LastHuntCutoffAt:  lastCutoff,
		LastCleanerAt:     lastCleaner,
		LastError:         lastErr,
		Counts:            w.db.GetArrCounts(w.rec.ID),
		Instances:         instances,
	}
}
