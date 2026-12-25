package api

import (
	"fmt"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/go-chi/chi/v5"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func statusForRequest(r *http.Request, wk *engine.ServerWorker) map[string]any {
	if auth.LibraryRestricted(r.Context()) {
		summary := wk.Summary()
		return map[string]any{"server": map[string]any{"id": summary.ID, "name": summary.Name, "connected": summary.Connected}}
	}
	return wk.GetStatus()
}

func setExportFilename(w http.ResponseWriter, name, extension string) {
	stamp := time.Now().UTC().Format("20060102T150405Z")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.%s"`, name, stamp, extension))
}

func parseSince(raw string) int64 {
	now := time.Now().Unix()
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1h":
		return now - 3600
	case "6h":
		return now - 6*3600
	case "24h":
		return now - 86400
	case "7d":
		return now - 7*86400
	case "30d":
		return now - 30*86400
	default:
		if ts, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && ts > 0 {
			return ts
		}
		return 0
	}
}

func resolveWebhookTargets(w http.ResponseWriter, r *http.Request, mgr *engine.Manager, srvTitle string) ([]*engine.ServerWorker, bool) {
	if pathSrv := config.SanitizeText(chi.URLParam(r, "serverID"), 64); pathSrv != "" {
		wk, ok := requireWorker(w, r, mgr)
		if !ok {
			return nil, false
		}
		return []*engine.ServerWorker{wk}, true
	}
	if srvID := config.SanitizeText(r.URL.Query().Get("server_id"), 64); srvID != "" {
		if !auth.CanAccessServerForRequest(r.Context(), srvID) {
			writeErr(w, http.StatusForbidden, "Access to this server is denied")
			return nil, false
		}
		if wk := mgr.GetWorker(srvID); wk != nil {
			return []*engine.ServerWorker{wk}, true
		}
		return nil, true
	}
	title := strings.TrimSpace(srvTitle)
	allowed := filterServersForUser(r, mgr.ListServers())
	var targets []*engine.ServerWorker
	for _, s := range allowed {
		if !s.Enabled {
			continue
		}
		if title != "" && !strings.EqualFold(s.ServerName, title) && !strings.EqualFold(s.Name, title) {
			continue
		}
		if wk := mgr.GetWorker(s.ID); wk != nil {
			targets = append(targets, wk)
		}
	}
	return targets, true
}

func registerServerRoutes(r chi.Router, database *db.DB, authSvc *auth.Service, mgr *engine.Manager) {
	registerActivityRoutes(r, database, authSvc, mgr)
	registerArrRoutes(r, database, authSvc, mgr)
	registerPreviewProviderRoutes(r, authSvc, mgr)
	// --- Multi-Server Scanner Read Routes ---
	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSessionOrAPIKey("read"))

		registerServerReadItemsRoutes(r, database, mgr)
		registerServerReadTransfersRoutes(r, database, mgr)
		registerServerReadHistoryRoutes(r, database, mgr)
	})

	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireSessionOrAPIKey("scan"))
		registerServerControlUploadsRoutes(r, database, authSvc, mgr)
		registerServerControlItemsRoutes(r, database, authSvc, mgr)
	})

	r.Route("/api/v1", func(r chi.Router) {
		registerServerWebhookPlexRoutes(r, authSvc, mgr)
		registerServerWebhookArrRoutes(r, authSvc, mgr)
		registerServerV1ControlRoutes(r, database, authSvc, mgr)
	})
}
