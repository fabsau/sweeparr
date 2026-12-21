package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/preview/mpg"
)

func (w *ServerWorker) previewProviderSettingsKey() string { return "preview_provider:" + w.rec.ID }

func clonePreviewProviderConfig(src *config.PreviewProviderConfig) config.PreviewProviderConfig {
	if src == nil {
		return config.DefaultPreviewProviderConfig()
	}
	cp := *src
	cp.Capabilities = append([]string(nil), src.Capabilities...)
	if len(cp.Capabilities) == 0 {
		cp.Capabilities = []string{"previews"}
	}
	cp.PathMappings = append([]config.PathMapping(nil), src.PathMappings...)
	cp.ExcludedLibraries = append([]string(nil), src.ExcludedLibraries...)
	return cp
}

// PreviewProviderSettings returns the server's preview provider config with its token redacted.
func (w *ServerWorker) PreviewProviderSettings() config.PreviewProviderConfig {
	w.mu.RLock()
	cfg := clonePreviewProviderConfig(w.cfg.PreviewProvider)
	w.mu.RUnlock()
	cfg.HasToken = cfg.Token != ""
	cfg.Token = ""
	return cfg
}

// SetPreviewProviderSettings validates, encrypts, persists, and activates preview provider settings.
func (w *ServerWorker) SetPreviewProviderSettings(next config.PreviewProviderConfig) error {
	w.mu.Lock()
	if w.ctx.Err() != nil {
		w.mu.Unlock()
		return errors.New("server is stopping")
	}
	prev := clonePreviewProviderConfig(w.cfg.PreviewProvider)
	if strings.TrimSpace(next.Token) == "" && prev.Token != "" {
		if !config.SameEndpointOrigin(prev.URL, next.URL) {
			w.mu.Unlock()
			return errors.New("auth token must be re-entered when changing preview provider URL")
		}
		next.Token = prev.Token
	}
	next.HasToken = false
	if err := next.Validate(); err != nil {
		w.mu.Unlock()
		return err
	}
	payload, err := json.Marshal(next)
	if err != nil {
		w.mu.Unlock()
		return err
	}
	enc, err := crypto.EncryptSecret(w.transferKey, crypto.DomainPreviewProvider, "server:"+w.rec.ID+":preview_provider", string(payload))
	if err != nil {
		w.mu.Unlock()
		return err
	}
	if err := w.db.SetAppSetting(w.previewProviderSettingsKey(), enc); err != nil {
		w.mu.Unlock()
		return errors.New("could not save preview provider settings")
	}
	w.cfg.PreviewProvider = &next
	w.mu.Unlock()

	w.db.AddEvent(w.rec.ID, "info", "config", fmt.Sprintf("Preview provider set to %s", next.Provider))
	w.wake()
	w.bumpVersion(true)
	return nil
}

// TestPreviewProvider verifies connectivity and server_id compatibility without saving changes.
func (w *ServerWorker) TestPreviewProvider(ctx context.Context, candidate config.PreviewProviderConfig) ([]mpg.ServerInfo, error) {
	if w.demoMode {
		return nil, errors.New("external preview provider tests are disabled in demo mode")
	}
	w.mu.RLock()
	prev := clonePreviewProviderConfig(w.cfg.PreviewProvider)
	w.mu.RUnlock()
	if strings.TrimSpace(candidate.Token) == "" && prev.Token != "" && config.SameEndpointOrigin(prev.URL, candidate.URL) {
		candidate.Token = prev.Token
	}
	if candidate.Provider == "" || candidate.Provider == config.PreviewProviderPlex {
		candidate.Provider = config.PreviewProviderMPG
	}
	if err := candidate.Validate(); err != nil {
		return nil, err
	}
	client := mpg.NewClient(candidate.URL, candidate.Token, candidate.SSLVerify)
	servers, err := client.TestConnection(ctx, candidate.ServerID)
	if err != nil {
		return servers, err
	}
	for _, s := range servers {
		if s.ID != candidate.ServerID {
			continue
		}
		var unsupported []string
		for _, capName := range candidate.Capabilities {
			if !slices.Contains(s.SupportedCapabilities, capName) {
				unsupported = append(unsupported, capName)
			}
		}
		if len(unsupported) > 0 {
			return servers, fmt.Errorf("MPG server %q does not support selected capabilities: %s (supported: %s)", s.ID, strings.Join(unsupported, ", "), strings.Join(s.SupportedCapabilities, ", "))
		}
		break
	}
	return servers, nil
}

func (w *ServerWorker) mpgClientFor(pp *config.PreviewProviderConfig) *mpg.Client {
	if w.demoMode || !pp.Enabled() {
		return nil
	}
	return mpg.NewClient(pp.URL, pp.Token, pp.SSLVerify)
}
