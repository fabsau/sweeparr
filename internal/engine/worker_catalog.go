package engine

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func triggersForItem(item *db.MediaItem, cfg config.ScannerConfig) []string {
	if item == nil || len(item.Missing) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(t string) {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	for _, c := range item.Missing {
		switch c {
		case "deep_analysis", "sonic":
			add("analyze")
		case "previews":
			add("previews")
		case "credits":
			add(c)
		case "voice":
			add("voice")
		case "loudness":
			add("loudness")
		case "chapters":
			if item.HasChapterBoundaries {
				add("chapter_thumbs")
			} else {
				// chapterThumbs cannot create missing chapter boundaries.
				add("metadata")
			}
		case "intro":
			if item.Kind == "episode" {
				add("intros")
			}
		case "ads":
			if item.IsDVR {
				add("ads")
			}
		}
	}
	return out
}

func (w *ServerWorker) inspectItem(ctx context.Context, ratingKey, library string, opts media.InspectOptions) (*db.MediaItem, error) {
	if si, ok := w.adapter.(media.ScopedInspector); ok {
		return si.InspectItemWithOptions(ctx, ratingKey, library, opts)
	}
	return w.adapter.InspectItem(ctx, ratingKey, library)
}

func itemWantsChapters(library, kind string, cfg config.ScannerConfig, disabledCaps []string, capModes map[string]string) bool {
	if kind != "" && kind != "movie" && kind != "episode" {
		return false
	}
	if kind == "" {
		kind = "episode"
	}
	_, missing := evaluateItemStatus(db.MediaItem{
		Library: library,
		Kind:    kind,
		Missing: []string{"chapters"},
	}, cfg, disabledCaps, capModes)
	return slices.Contains(missing, "chapters")
}

func evaluateItemStatus(it db.MediaItem, cfg config.ScannerConfig, disabledCaps []string, capModes map[string]string) (string, []string) {
	wanted := map[string]bool{}
	if caps, ok := cfg.LibraryCapabilities[it.Library]; ok {
		for _, c := range caps {
			wanted[c] = true
		}
	} else {
		trigList := cfg.Triggers
		if custom, ok := cfg.LibraryTriggers[it.Library]; ok && len(custom) > 0 {
			trigList = custom
		}
		for _, t := range trigList {
			switch t {
			case "analyze":
				if it.Kind == "movie" || it.Kind == "episode" {
					wanted["voice"] = true
					wanted["deep_analysis"] = true
				} else if it.Kind == "track" {
					wanted["sonic"] = true
				}
				wanted["loudness"] = true
			case "loudness":
				wanted["loudness"] = true
			case "chapters":
				if it.Kind == "movie" || it.Kind == "episode" {
					wanted["chapters"] = true
				}
			case "intros":
				if it.Kind == "episode" {
					wanted["intro"] = true
				}
				if it.Kind == "movie" || it.Kind == "episode" {
					wanted["credits"] = true
				}
			case "ads":
				if it.Kind == "movie" || it.Kind == "episode" {
					wanted["ads"] = true
				}
			}
		}
	}
	disabledSet := map[string]bool{}
	if cfg.RespectPlexLibrarySettings {
		for _, dc := range disabledCaps {
			if cfg.PreviewProvider.EnabledForCapability(it.Library, dc) {
				continue
			}
			disabledSet[dc] = true
			delete(wanted, dc)
		}
		for capName, mode := range capModes {
			if cfg.PreviewProvider.EnabledForCapability(it.Library, capName) {
				continue
			}
			if mode == "disabled" {
				disabledSet[capName] = true
				delete(wanted, capName)
			} else if mode == "recorded_only" && !it.IsDVR {
				disabledSet[capName] = true
				delete(wanted, capName)
			}
		}
	}
	filteredMissing := make([]string, 0, len(it.Missing))
	status := "complete"
	for _, m := range it.Missing {
		if m == "ads" && !it.IsDVR || m == "intro" && it.Kind != "episode" {
			continue
		}
		if disabledSet[m] {
			continue
		}
		if !wanted[m] {
			continue
		}
		filteredMissing = append(filteredMissing, m)
		status = "pending"
	}
	return status, filteredMissing
}

func (w *ServerWorker) startCatalogSync(full bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.indexing || w.ctx.Err() != nil {
		return
	}
	full = full || w.fullRefresh
	w.refreshReq = false
	w.fullRefresh = false
	w.indexing = true
	w.indexDone = 0
	w.indexTotal = 0
	w.work.Go(func() { w.syncCatalog(full) })
}

func (w *ServerWorker) syncCatalog(full bool) {
	w.bumpVersion(false)

	defer func() {
		w.mu.Lock()
		w.indexing = false
		w.mu.Unlock()
		w.bumpVersion(true)
		w.wake()
	}()

	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Minute)
	defer cancel()
	secs, err := w.adapter.Sections(ctx)
	if err != nil {
		w.db.AddEvent(w.rec.ID, "warning", "sync", fmt.Sprintf("Catalog sync failed: %v", err))
		return
	}
	if secs == nil {
		w.db.AddEvent(w.rec.ID, "warning", "sync", "Missing Plex section snapshot")
		return
	}
	if w.getCfgSnapshot().LibraryDiscoveryPending {
		selections := map[string][]string{}
		titles := []string{}
		ready := true
		for _, sec := range secs {
			modes, err := w.adapter.LibraryCapModes(ctx, sec.Key)
			if err != nil {
				ready = false
				break
			}
			caps := []string{}
			for _, cap := range config.AllCapabilities {
				if modes[cap] != "disabled" && capabilityForSection(cap, sec.Type) {
					caps = append(caps, cap)
				}
			}
			selections[sec.Title] = caps
			titles = append(titles, sec.Title)
		}
		if ready {
			w.mu.Lock()
			if w.cfg.LibraryDiscoveryPending {
				w.cfg.EnabledLibraries = titles
				w.cfg.LibraryCapabilities = selections
				w.cfg.LibraryDiscoveryPending = false
				_ = w.db.UpdateServerConfig(w.rec.ID, w.scannerSettings(w.cfg))
			}
			w.mu.Unlock()
		}
	}
	w.mu.RLock()
	cfg := w.cfg
	pageSize := cfg.BulkPageSize
	w.mu.RUnlock()
	totalCount := 0
	partial := false
	lastBump := time.Time{}
	discovered := []db.LibrarySummary{}
	empty := map[string]bool{}
	for _, sec := range secs {
		capModes, err := w.adapter.LibraryCapModes(ctx, sec.Key)
		var disabled []string
		if err == nil {
			_ = w.db.SetLibraryCapModes(w.rec.ID, sec.Title, capModes)
			for capName, mode := range capModes {
				if mode == "disabled" {
					disabled = append(disabled, capName)
				}
			}
			_ = w.db.SetLibraryDisabledCaps(w.rec.ID, sec.Title, disabled)
		}
		discovered = append(discovered, discoveredLibrary(sec, capModes, disabled))
	}
	// The complete section list is authoritative independently of slow or
	// unavailable item pages in unrelated libraries.
	if ctx.Err() != nil {
		return
	}
	if err := w.reconcileLibraries(discovered, nil); err != nil {
		w.db.AddEvent(w.rec.ID, "error", "sync", "Could not reconcile libraries: "+err.Error())
		return
	}
	w.bumpVersion(true)
	for index, sec := range secs {
		capModes, disabled := discovered[index].CapModes, discovered[index].DisabledCaps
		if !slices.Contains(cfg.EnabledLibraries, sec.Title) {
			continue
		}
		start := 0
		batchSize := min(pageSize, 100)
		for {
			select {
			case <-w.stopCh:
				return
			default:
			}
			// Leave metadata capacity available for playback and exact file checks
			// during congestion. Resume at the same offset after the quiet period.
			for {
				w.mu.RLock()
				wait := time.Until(w.bulkRetryAt)
				w.mu.RUnlock()
				if wait <= 0 {
					break
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
			}
			pageCtx, pageCancel := context.WithTimeout(ctx, 60*time.Second)
			items, tot, err := w.adapter.ListSectionItems(pageCtx, sec, start, batchSize)
			pageCancel()
			if err != nil && batchSize > 25 && ctx.Err() == nil {
				batchSize = max(25, batchSize/2)
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Second):
				}
				continue
			}
			if err != nil {
				partial = true
				w.db.AddEvent(w.rec.ID, "warning", "sync", fmt.Sprintf("Failed syncing %s: %v", sec.Title, err))
				break
			}
			if len(items) == 0 {
				if start == 0 && tot == 0 {
					empty[sec.Title] = true
				} else {
					partial = true
				}
				break
			}
			if !w.demoMode {
				w.db.ApplyChapterEvidence(w.rec.ID, items)
				if err := w.applyCatalogMarkerChecks(items); err != nil {
					partial = true
					w.db.AddEvent(w.rec.ID, "warning", "sync", "Could not read marker checks for "+sec.Title)
					break
				}
			}
			for i := range items {
				st, miss := evaluateItemStatus(items[i], cfg, disabled, capModes)
				items[i].Status = st
				items[i].Missing = miss
			}
			if err := w.storeEnabledItems(items); err != nil {
				partial = true
				w.db.AddEvent(w.rec.ID, "error", "sync", "Could not save catalog page for "+sec.Title)
				break
			}
			totalCount += len(items)
			start += len(items)
			w.mu.Lock()
			w.indexLib = sec.Title
			w.indexDone = start
			w.indexTotal = tot
			w.mu.Unlock()
			if time.Since(lastBump) >= 2*time.Second {
				w.bumpVersion(false)
				lastBump = time.Now()
			}
			if start >= tot {
				break
			}
		}
	}
	if ctx.Err() != nil {
		partial = true
	}
	if !partial && len(empty) > 0 {
		if err := w.reconcileLibraries(discovered, empty); err != nil {
			partial = true
			w.db.AddEvent(w.rec.ID, "error", "sync", "Could not reconcile libraries: "+err.Error())
		}
	}
	mode := "delta"
	if full {
		mode = "full"
	}
	w.RelinkArrCatalogToPlex()
	if partial {
		w.db.AddEvent(w.rec.ID, "warning", "sync", fmt.Sprintf("Catalog %s sync incomplete (%d items retained from successful pages)", mode, totalCount))
		return
	}
	w.db.AddEvent(w.rec.ID, "info", "sync", fmt.Sprintf("Catalog %s sync complete (%d items)", mode, totalCount))
	w.startReconciliation()
}
