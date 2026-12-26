package engine

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

// Integration settings are loaded separately from encrypted storage. Never
// copy runtime credentials into scanner JSON when saving the selection.
func (w *ServerWorker) scannerSettings(cfg config.ScannerConfig) config.ScannerConfig {
	cfg.Uploads = w.rec.Config.Uploads
	cfg.Arr = w.rec.Config.Arr
	cfg.PreviewProvider = w.rec.Config.PreviewProvider
	return cfg
}

// Settings retain disabled sections for re-enabling. Only sections still
// advertised by Plex may keep per-library scanner configuration.
func retainSections(cfg config.ScannerConfig, titles []string) config.ScannerConfig {
	absent := func(name string) bool { return !slices.Contains(titles, name) }
	cfg.EnabledLibraries = slices.DeleteFunc(slices.Clone(cfg.EnabledLibraries), absent)
	cfg.LibraryPriority = slices.DeleteFunc(slices.Clone(cfg.LibraryPriority), absent)
	filter := func(values map[string][]string) map[string][]string {
		out := maps.Clone(values)
		maps.DeleteFunc(out, func(name string, _ []string) bool { return absent(name) })
		return out
	}
	cfg.LibraryCapabilities = filter(cfg.LibraryCapabilities)
	cfg.LibraryTriggers = filter(cfg.LibraryTriggers)
	cfg.BestEffort = filter(cfg.BestEffort)
	return cfg
}

func (w *ServerWorker) reconcileLibraries(discovered []db.LibrarySummary, empty map[string]bool) error {
	titles := make([]string, 0, len(discovered))
	for _, lib := range discovered {
		titles = append(titles, lib.Title)
	}
	w.mu.Lock()
	if w.cfg.LibraryDiscoveryPending || w.ctx.Err() != nil {
		w.mu.Unlock()
		return errors.New("library discovery incomplete")
	}
	next := retainSections(w.cfg, titles)
	n, err := w.db.ReconcileLibraries(w.rec.ID, w.scannerSettings(next), titles, empty)
	if err == nil {
		w.cfg = next
		w.discoveredLibs = discovered
	}
	w.mu.Unlock()
	if err != nil {
		return err
	}
	w.pruneDisabledTriggers()
	if n > 0 {
		w.db.AddEvent(w.rec.ID, "info", "sync", fmt.Sprintf("Removed %d catalog entries from disabled, missing or empty libraries", n))
	}
	return nil
}

func (w *ServerWorker) pruneDisabledTriggers() {
	w.arrMu.Lock()
	defer w.arrMu.Unlock()
	enabled := w.getCfgSnapshot().EnabledLibraries
	before := len(w.arrTriggers)
	maps.DeleteFunc(w.arrTriggers, func(_ string, t *PendingArrTrigger) bool {
		return !slices.Contains(enabled, t.Library)
	})
	if len(w.arrTriggers) != before {
		w.persistArrOrReportLocked()
	}
}

// Serialize the selection check and catalog write with removal. In-flight
// webhooks and catalog pages must not put disabled libraries back.
func (w *ServerWorker) storeEnabledItems(items []db.MediaItem) error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	for _, item := range items {
		if !slices.Contains(w.cfg.EnabledLibraries, item.Library) {
			return ErrLibraryDenied
		}
	}
	return w.db.UpsertItems(w.rec.ID, items)
}

func activeLibraries(all []db.LibrarySummary, enabled []string) []db.LibrarySummary {
	out := make([]db.LibrarySummary, 0, len(enabled))
	for _, lib := range all {
		if slices.Contains(enabled, lib.Title) {
			out = append(out, lib)
		}
	}
	return out
}

func discoveredLibrary(sec media.Section, modes map[string]string, disabled []string) db.LibrarySummary {
	kind := map[string]string{"movie": "movie", "show": "episode", "artist": "track"}[sec.Type]
	return db.LibrarySummary{Title: sec.Title, Kind: kind, Pct: 100, CapModes: modes, DisabledCaps: disabled, CapStats: map[string]db.CapStat{}}
}

func mergeDiscoveredLibraries(libs, discovered []db.LibrarySummary) []db.LibrarySummary {
	seen := map[string]bool{}
	for _, lib := range libs {
		seen[lib.Title] = true
	}
	for _, lib := range discovered {
		if !seen[lib.Title] {
			libs = append(libs, lib)
		}
	}
	sort.Slice(libs, func(i, j int) bool { return strings.ToLower(libs[i].Title) < strings.ToLower(libs[j].Title) })
	return libs
}

// Register only against a catalog entry that survived the latest selection.
// In particular an Arr trigger can outlive the catalog page it just saved.
func (w *ServerWorker) registerCatalogUpload(j db.UploadJob) (bool, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	item, err := w.db.GetItem(w.rec.ID, j.ItemKey)
	if err != nil {
		return false, err
	}
	if item == nil || item.Library != j.Library || !slices.Contains(w.cfg.EnabledLibraries, j.Library) {
		return false, ErrLibraryDenied
	}
	return w.db.AddUpload(w.rec.ID, j)
}
