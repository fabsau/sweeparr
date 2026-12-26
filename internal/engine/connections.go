package engine

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

// Connection probes use the same restricted adapter as GUI-configured workers.
func (m *Manager) connectionRecord(id, name, rawURL, token string, verify bool) (db.ServerRecord, string, error) {
	rec := db.ServerRecord{Kind: "plex", Enabled: true}
	cleanURL, err := config.ValidatePlexURL(rawURL)
	if err != nil {
		return rec, "", err
	}
	if id != "" {
		worker := m.GetWorker(id)
		if worker == nil {
			return rec, "", errors.New("server not found")
		}
		worker.mu.RLock()
		rec = worker.rec
		worker.mu.RUnlock()
		if strings.TrimSpace(token) == "" {
			if !config.SameEndpointOrigin(rec.URL, cleanURL) {
				return rec, "", errors.New("Plex token must be re-entered when changing server URL")
			}
			token, err = crypto.DecryptSecret(m.env.MasterKey, crypto.DomainPlex, "server:"+rec.ID+":token", rec.TokenEnc)
			if err != nil {
				return rec, "", errors.New("saved token could not be read")
			}
		}
	}
	rec.URL = cleanURL
	token, err = config.ValidateSecretValue(token, "Plex token")
	if err != nil {
		return rec, "", err
	}
	candidate, err := config.ServerNameID(name)
	if err != nil {
		return rec, "", err
	}
	for _, server := range m.ListServers() {
		existing, _ := config.ServerNameID(server.Name)
		if server.ID != id && (strings.EqualFold(server.ID, candidate) || existing == candidate) {
			return rec, "", errors.New("A server with this API name already exists; choose a different name")
		}
	}
	rec.Name = strings.TrimSpace(name)
	if rec.Name == "" {
		return rec, "", errors.New("server name is required")
	}
	rec.SSLVerify = verify
	return rec, token, nil
}

func (m *Manager) TestConnection(ctx context.Context, id, name, rawURL, token string, verify bool) (media.ServerIdentity, error) {
	rec, token, err := m.connectionRecord(id, name, rawURL, token, verify)
	if err != nil {
		return media.ServerIdentity{}, err
	}
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	identity, err := m.factory(rec, token).Identity(probe)
	if err != nil {
		return media.ServerIdentity{}, errors.New("Plex connection failed; check the URL, token and TLS settings")
	}
	return identity, nil
}

func (m *Manager) UpdateConnection(id, name, rawURL, token string, verify bool) (ServerSummary, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if m.closed {
		return ServerSummary{}, errors.New("server manager is stopping")
	}
	rec, token, err := m.connectionRecord(id, name, rawURL, token, verify)
	if err != nil {
		return ServerSummary{}, err
	}
	rec.TokenEnc, err = crypto.EncryptSecret(m.env.MasterKey, crypto.DomainPlex, "server:"+rec.ID+":token", token)
	if err != nil {
		return ServerSummary{}, err
	}
	old := m.GetWorker(id)
	if old == nil {
		return ServerSummary{}, errors.New("server not found")
	}
	old.Stop()
	// Every loop has exited before replacing its connection and persisted record.
	rec.Config = old.scannerSettings(old.getCfgSnapshot())
	if err := m.db.UpsertServer(rec); err != nil {
		previous := old.rec
		previous.Config = rec.Config
		oldToken, _ := crypto.DecryptSecret(m.env.MasterKey, crypto.DomainPlex, "server:"+previous.ID+":token", previous.TokenEnc)
		replacement := m.newWorker(previous, oldToken)
		m.mu.Lock()
		m.workers[id] = replacement
		m.mu.Unlock()
		replacement.Start()
		return ServerSummary{}, errors.New("connection could not be saved")
	}
	next := m.newWorker(rec, token)
	m.mu.Lock()
	m.workers[id] = next
	m.mu.Unlock()
	next.Start()
	return next.Summary(), nil
}

func (w *ServerWorker) Done() <-chan struct{} { return w.ctx.Done() }
