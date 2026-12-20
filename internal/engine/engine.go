package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
	"github.com/fabsau/sweeparr/internal/media/plex"
)

const gib = 1024 * 1024 * 1024

type AdapterFactory func(srv db.ServerRecord, token string) media.Adapter

type Manager struct {
	db      *db.DB
	env     config.EnvConfig
	factory AdapterFactory

	lifecycle sync.Mutex
	closed    bool
	mu        sync.RWMutex
	workers   map[string]*ServerWorker
	order     []string
}

func NewManager(database *db.DB, env config.EnvConfig, factory AdapterFactory) (*Manager, error) {
	if env.DemoMode && factory == nil {
		return nil, fmt.Errorf("demo requires a simulated media adapter")
	}
	if factory == nil {
		factory = func(srv db.ServerRecord, token string) media.Adapter {
			return plex.NewRestrictedClient(srv.URL, token, srv.SSLVerify)
		}
	}
	m := &Manager{
		db:      database,
		env:     env,
		factory: factory,
		workers: map[string]*ServerWorker{},
	}
	if err := m.bootstrapServers(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) bootstrapServers() error {
	existing, err := m.db.ListServers()
	if err != nil {
		return err
	}
	for _, s := range existing {
		tok, _ := crypto.DecryptSecret(m.env.MasterKey, crypto.DomainPlex, "server:"+s.ID+":token", s.TokenEnc)
		w := m.newWorker(s, tok)
		w.demoMode = m.env.DemoMode
		m.workers[s.ID] = w
		m.order = append(m.order, s.ID)
	}
	return nil
}

func (m *Manager) StartAll() {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, w := range m.workers {
		w.Start()
	}
}

func (m *Manager) StopAll() {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.closed = true
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, w := range m.workers {
		w.stop()
	}
	for _, w := range m.workers {
		w.work.Wait()
	}
}

type ServerSummary struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	URL        string `json:"url"`
	SSLVerify  bool   `json:"ssl_verify"`
	Enabled    bool   `json:"enabled"`
	Connected  bool   `json:"connected"`
	ServerName string `json:"server_name"`
	Version    string `json:"version"`
}

func (m *Manager) ListServers() []ServerSummary {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ServerSummary, 0, len(m.workers))
	seen := make(map[string]bool, len(m.workers))
	for _, id := range m.order {
		if w, ok := m.workers[id]; ok {
			out = append(out, w.Summary())
			seen[id] = true
		}
	}
	if len(seen) < len(m.workers) {
		var extra []ServerSummary
		for id, w := range m.workers {
			if !seen[id] {
				extra = append(extra, w.Summary())
			}
		}
		sort.Slice(extra, func(i, j int) bool { return extra[i].ID < extra[j].ID })
		out = append(out, extra...)
	}
	return out
}

func (m *Manager) GetWorker(id string) *ServerWorker {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.workers[id]
}

func (m *Manager) AddServer(ctx context.Context, name, kind, rawURL, token string, sslVerify bool) (ServerSummary, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if m.closed {
		return ServerSummary{}, fmt.Errorf("server manager is stopping")
	}
	if kind != "plex" {
		return ServerSummary{}, fmt.Errorf("unsupported server kind %q (only 'plex' is currently enabled)", kind)
	}
	cleanURL, err := config.ValidatePlexURL(rawURL)
	if err != nil {
		return ServerSummary{}, err
	}
	id, err := config.ServerNameID(name)
	if err != nil {
		return ServerSummary{}, err
	}
	for _, server := range m.ListServers() {
		existingID, _ := config.ServerNameID(server.Name)
		if strings.EqualFold(server.ID, id) || existingID == id {
			return ServerSummary{}, fmt.Errorf("A server with this API name already exists; choose a different name")
		}
	}
	encTok, err := crypto.EncryptSecret(m.env.MasterKey, crypto.DomainPlex, "server:"+id+":token", token)
	if err != nil {
		return ServerSummary{}, err
	}
	rec := db.ServerRecord{
		ID:        id,
		Name:      name,
		Kind:      kind,
		URL:       cleanURL,
		TokenEnc:  encTok,
		SSLVerify: sslVerify,
		Enabled:   true,
		Config:    config.DefaultScannerConfig(),
		CreatedAt: time.Now().Unix(),
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	adapter := m.factory(rec, token)
	discovered := []db.LibrarySummary{}
	sections, err := adapter.Sections(ctx)
	if err != nil {
		return ServerSummary{}, fmt.Errorf("Could not discover Plex libraries; check the connection and try again")
	}
	for _, sec := range sections {
		modes, err := adapter.LibraryCapModes(ctx, sec.Key)
		if err != nil {
			return ServerSummary{}, fmt.Errorf("Could not discover library capabilities; check the Plex token and try again")
		}
		disabled := []string{}
		for cap, mode := range modes {
			if mode == "disabled" {
				disabled = append(disabled, cap)
			}
		}
		discovered = append(discovered, discoveredLibrary(sec, modes, disabled))
		rec.Config.EnabledLibraries = append(rec.Config.EnabledLibraries, sec.Title)
		caps := []string{}
		for _, cap := range config.AllCapabilities {
			if modes[cap] != "disabled" && capabilityForSection(cap, sec.Type) {
				caps = append(caps, cap)
			}
		}
		rec.Config.LibraryCapabilities[sec.Title] = caps
	}
	if err := m.db.UpsertServer(rec); err != nil {
		return ServerSummary{}, err
	}
	for _, sec := range sections {
		disabled := []string{}
		enabled := map[string]bool{}
		for _, cap := range rec.Config.LibraryCapabilities[sec.Title] {
			enabled[cap] = true
		}
		for _, cap := range config.AllCapabilities {
			if !enabled[cap] {
				disabled = append(disabled, cap)
			}
		}
		_ = m.db.SetLibraryDisabledCaps(rec.ID, sec.Title, disabled)
	}

	w := m.newWorker(rec, token)
	w.discoveredLibs = discovered
	w.Start()
	m.mu.Lock()
	m.workers[rec.ID] = w
	m.order = append(m.order, rec.ID)
	m.mu.Unlock()
	return w.Summary(), nil
}

func (m *Manager) DeleteServer(id string) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if m.closed {
		return fmt.Errorf("server manager is stopping")
	}
	m.mu.Lock()
	w, ok := m.workers[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("server not found")
	}
	delete(m.workers, id)
	nextOrder := m.order[:0]
	for _, oid := range m.order {
		if oid != id {
			nextOrder = append(nextOrder, oid)
		}
	}
	m.order = nextOrder
	m.mu.Unlock()
	w.Stop()
	return m.db.DeleteServer(id)
}

func (m *Manager) newWorker(rec db.ServerRecord, token string) *ServerWorker {
	w := newServerWorker(m.db, rec, m.factory(rec, token))
	w.demoMode = m.env.DemoMode
	w.transferKey = m.env.MasterKey
	if stored := m.db.GetAppSetting(w.transferTuningKey()); stored != "" {
		raw, err := crypto.DecryptSecret(m.env.MasterKey, crypto.DomainTransfers, "server:"+rec.ID+":transfer_tuning", stored)
		var tuning TransferTuning
		if err == nil && json.Unmarshal([]byte(raw), &tuning) == nil {
			if next, err := tuning.apply(w.cfg.Uploads); err == nil {
				w.cfg.Uploads = next
			}
		}
	}
	if stored := m.db.GetAppSetting(w.arrSettingsKey()); stored != "" {
		raw, err := crypto.DecryptSecret(m.env.MasterKey, crypto.DomainArr, "server:"+rec.ID+":arr_settings", stored)
		var arrCfg config.ArrConfig
		if err == nil && json.Unmarshal([]byte(raw), &arrCfg) == nil && arrCfg.Validate() == nil {
			w.cfg.Arr = &arrCfg
		}
	}
	if stored := m.db.GetAppSetting(w.previewProviderSettingsKey()); stored != "" {
		raw, err := crypto.DecryptSecret(m.env.MasterKey, crypto.DomainPreviewProvider, "server:"+rec.ID+":preview_provider", stored)
		var ppCfg config.PreviewProviderConfig
		if err == nil && json.Unmarshal([]byte(raw), &ppCfg) == nil && ppCfg.Validate() == nil {
			w.cfg.PreviewProvider = &ppCfg
		}
	}
	if w.cfg.Uploads != nil && w.cfg.Uploads.Enabled {
		w.uploadPaused = m.db.GetAppSetting(uploadPauseKey(rec.ID)) == "true"
	}
	if w.cfg.Arr != nil && w.cfg.Arr.Enabled {
		w.arrPaused = m.db.GetAppSetting(arrPauseKey(rec.ID)) == "true"
	}
	return w
}

func capabilityForSection(cap, kind string) bool {
	switch kind {
	case "movie":
		return cap != "intro" && cap != "sonic"
	case "show":
		return cap != "sonic"
	case "artist":
		return cap == "sonic" || cap == "loudness"
	}
	return false
}
