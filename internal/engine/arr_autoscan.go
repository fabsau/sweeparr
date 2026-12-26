package engine

import (
	"context"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

// PendingArrTrigger tracks a debounced/coalesced Arr directory refresh + capability scan batch.
type PendingArrTrigger struct {
	WaitingFor       string   `json:"waiting_for,omitempty"`
	ID               string   `json:"id"`
	Source           string   `json:"source"`
	Actor            string   `json:"actor"`
	Library          string   `json:"library"`
	SectionKey       string   `json:"section_key"`
	Dir              string   `json:"dir"`
	FileCount        int      `json:"file_count"`
	Titles           []string `json:"titles,omitempty"`
	State            string   `json:"state"` // debouncing | refreshing_plex | syncing | queued
	FirstSeenAt      int64    `json:"first_seen_at"`
	RefreshRequested bool     `json:"refresh_requested,omitempty"`
	FiresAt          int64    `json:"fires_at"`

	files    map[string]struct{}
	attempts int
}

// ArrSubmitResult summarizes how an incoming Arr webhook batch was accepted/coalesced.
type ArrSubmitResult struct {
	Accepted  bool                `json:"accepted"`
	Coalesced bool                `json:"coalesced"`
	Triggers  []PendingArrTrigger `json:"triggers"`
}

func isMediaFilePath(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	switch ext {
	case ".mkv", ".mp4", ".m4v", ".avi", ".mov", ".ts", ".m2ts", ".wmv", ".webm",
		".flac", ".mp3", ".m4a", ".ogg", ".opus", ".wav", ".alac", ".aac", ".wma", ".aiff",
		".srt", ".ass", ".ssa", ".sub", ".vtt", ".nfo":
		return true
	default:
		return false
	}
}

func normalizeArrPath(raw string, mappings []config.PathMapping) string {
	p := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if p == "" {
		return ""
	}
	// Apply longest-prefix Arr -> Plex mapping
	bestLen := 0
	mapped := p
	for _, m := range mappings {
		rem := strings.TrimRight(strings.ReplaceAll(m.Remote, "\\", "/"), "/")
		loc := strings.TrimRight(strings.ReplaceAll(m.Local, "\\", "/"), "/")
		if rem == "" || loc == "" {
			continue
		}
		if (p == rem || strings.HasPrefix(p, rem+"/")) && len(rem) > bestLen {
			bestLen = len(rem)
			mapped = loc + p[len(rem):]
		}
	}
	return path.Clean(mapped)
}

func dirForArrPath(p string) string {
	if p == "" {
		return ""
	}
	if isMediaFilePath(p) {
		return path.Dir(p)
	}
	return strings.TrimRight(p, "/")
}

func matchSectionForPath(sections []media.Section, dirPath, libraryHint string) (media.Section, bool) {
	bestLen := 0
	var best media.Section
	found := false
	if dirPath != "" {
		normDir := strings.TrimRight(dirPath, "/")
		for _, sec := range sections {
			for _, loc := range sec.Locations {
				normLoc := strings.TrimRight(strings.ReplaceAll(loc, "\\", "/"), "/")
				if normLoc == "" {
					continue
				}
				if (normDir == normLoc || strings.HasPrefix(normDir, normLoc+"/")) && len(normLoc) > bestLen {
					bestLen = len(normLoc)
					best = sec
					found = true
				}
			}
		}
	}
	if found {
		return best, true
	}
	if hint := strings.TrimSpace(libraryHint); hint != "" {
		for _, sec := range sections {
			if strings.EqualFold(sec.Title, hint) {
				return sec, true
			}
		}
	}
	return media.Section{}, false
}

func (w *ServerWorker) getCfgSnapshot() config.ScannerConfig {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.cfg
}

// SubmitArrEvent coalesces incoming Sonarr/Radarr/Lidarr/script paths by (library, directory)
// with a sliding debounce window so full season or album imports trigger ONE targeted Plex refresh
// followed by automatic capability analysis of all picked-up items.
func (w *ServerWorker) SubmitArrEvent(ctx context.Context, source, actor, libraryHint string, rawPaths []string, titles []string, libraryAccess ...func(string) bool) (ArrSubmitResult, error) {
	return w.SubmitArrInstanceEvent(ctx, source, "", actor, libraryHint, rawPaths, titles, libraryAccess...)
}

func (w *ServerWorker) SubmitArrInstanceEvent(ctx context.Context, source, instance, actor, libraryHint string, rawPaths, titles []string, libraryAccess ...func(string) bool) (ArrSubmitResult, error) {
	cfg := w.getCfgSnapshot()
	if !cfg.ArrAutoscanEnabled {
		return ArrSubmitResult{Accepted: false}, fmt.Errorf("Arr auto-scan is disabled for this server")
	}
	if strings.TrimSpace(source) == "" {
		source = "Arr"
	}
	if strings.TrimSpace(actor) == "" {
		actor = source
	}

	sections, err := w.adapter.Sections(ctx)
	if err != nil {
		return ArrSubmitResult{}, fmt.Errorf("fetch media server libraries: %w", err)
	}

	canAccess := func(section media.Section) bool {
		return slices.Contains(cfg.EnabledLibraries, section.Title) && (len(libraryAccess) == 0 || libraryAccess[0](section.Title))
	}

	// Group paths by (sectionKey, targetDir)
	type groupKey struct {
		sec media.Section
		dir string
	}
	grouped := map[string]*struct {
		key   groupKey
		files []string
	}{}

	if len(rawPaths) == 0 && strings.TrimSpace(libraryHint) != "" {
		if sec, ok := matchSectionForPath(sections, "", libraryHint); ok && canAccess(sec) {
			id := sec.Key + "|"
			grouped[id] = &struct {
				key   groupKey
				files []string
			}{key: groupKey{sec: sec, dir: ""}}
		}
	}

	var candidates []config.ArrInstance
	instanceMatched := false
	if cfg.Arr != nil {
		for _, inst := range cfg.Arr.Instances {
			if cfg.Arr.Enabled && !inst.Enabled {
				continue
			}
			if (strings.EqualFold(source, "sonarr") || strings.EqualFold(source, "radarr")) && !strings.EqualFold(inst.Kind, source) {
				continue
			}
			if libraryHint != "" && inst.Library != "" && !strings.EqualFold(inst.Library, libraryHint) {
				continue
			}
			if instance != "" {
				if strings.EqualFold(inst.Name, instance) {
					candidates = []config.ArrInstance{inst}
					instanceMatched = true
					break
				}
				continue
			}
			candidates = append(candidates, inst)
		}
	}
	if strings.TrimSpace(instance) != "" && !instanceMatched {
		return ArrSubmitResult{Accepted: false}, fmt.Errorf("unknown or disabled Arr instance %q", instance)
	}
	for _, rp := range rawPaths {
		mapped := normalizeArrPath(rp, nil)
		selected := ""
		for _, inst := range candidates {
			p := normalizeArrPath(rp, inst.PathMappings)
			if p == mapped {
				continue
			}
			if selected != "" && p != selected {
				return ArrSubmitResult{}, fmt.Errorf("ambiguous Arr path mapping: specify the configured instance name")
			}
			selected = p
		}
		if selected != "" {
			mapped = selected
		}
		if mapped == "" {
			continue
		}
		dir := dirForArrPath(mapped)
		sec, ok := matchSectionForPath(sections, dir, libraryHint)
		if !ok || !canAccess(sec) {
			continue
		}
		id := sec.Key + "|" + dir
		g, exists := grouped[id]
		if !exists {
			g = &struct {
				key   groupKey
				files []string
			}{key: groupKey{sec: sec, dir: dir}}
			grouped[id] = g
		}
		g.files = append(g.files, mapped)
	}

	if len(grouped) == 0 {
		return ArrSubmitResult{Accepted: false}, nil
	}

	now := time.Now().Unix()
	debounce := int64(cfg.WebhookDebounceSeconds)
	maxWait := int64(cfg.WebhookMaxWaitSeconds)
	if maxWait < debounce {
		maxWait = debounce
	}

	anyCoalesced := false
	out := make([]PendingArrTrigger, 0, len(grouped))

	w.arrMu.Lock()
	if w.arrTriggers == nil {
		w.arrTriggers = map[string]*PendingArrTrigger{}
	}
	// Stage all updates and validate full capacity before mutating in-memory state.
	newEntries := 0
	for id := range grouped {
		if _, exists := w.arrTriggers[id]; !exists {
			newEntries++
		}
	}
	if len(w.arrTriggers)+newEntries > 1024 {
		w.arrMu.Unlock()
		return ArrSubmitResult{}, fmt.Errorf("pending Arr import queue is full; retry this webhook later")
	}

	type savedTrigger struct {
		ptr *PendingArrTrigger
		val PendingArrTrigger
	}
	prevTriggers := make(map[string]*savedTrigger, len(grouped))
	stagedEvents := make([]string, 0, len(grouped))
	for id, g := range grouped {
		existing, ok := w.arrTriggers[id]
		if ok {
			cp := *existing
			cp.files = make(map[string]struct{}, len(existing.files))
			for f := range existing.files {
				cp.files[f] = struct{}{}
			}
			cp.Titles = append([]string(nil), existing.Titles...)
			prevTriggers[id] = &savedTrigger{ptr: existing, val: cp}
		} else {
			prevTriggers[id] = nil
		}
		if ok && existing.State == "debouncing" {
			anyCoalesced = true
			existing.RefreshRequested = false
			if existing.attempts >= 8 {
				existing.FirstSeenAt = now
				existing.attempts = 0
			}
			for _, f := range g.files {
				existing.files[f] = struct{}{}
			}
			existing.FileCount = len(existing.files)
			if existing.FileCount == 0 {
				existing.FileCount = 1
			}
			for _, tt := range titles {
				tt = strings.TrimSpace(tt)
				if tt != "" && !containsString(existing.Titles, tt) && len(existing.Titles) < 10 {
					existing.Titles = append(existing.Titles, tt)
				}
			}
			nextFire := now + debounce
			capFire := existing.FirstSeenAt + maxWait
			if nextFire > capFire {
				nextFire = capFire
			}
			existing.FiresAt = nextFire
			out = append(out, *existing)
		} else {
			fileMap := map[string]struct{}{}
			// An import arriving during a refresh starts the next batch without
			// dropping files still being processed by the previous batch.
			if existing != nil {
				for file := range existing.files {
					fileMap[file] = struct{}{}
				}
			}
			for _, f := range g.files {
				fileMap[f] = struct{}{}
			}
			fc := len(fileMap)
			if fc == 0 {
				fc = 1
			}
			cleanTitles := make([]string, 0, len(titles))
			for _, tt := range titles {
				tt = strings.TrimSpace(tt)
				if tt != "" && !containsString(cleanTitles, tt) && len(cleanTitles) < 10 {
					cleanTitles = append(cleanTitles, tt)
				}
			}
			tr := &PendingArrTrigger{
				ID:          id,
				Source:      source,
				Actor:       actor,
				Library:     g.key.sec.Title,
				SectionKey:  g.key.sec.Key,
				Dir:         g.key.dir,
				FileCount:   fc,
				Titles:      cleanTitles,
				State:       "debouncing",
				FirstSeenAt: now,
				FiresAt:     now + debounce,
				files:       fileMap,
			}
			w.arrTriggers[id] = tr
			out = append(out, *tr)
			stagedEvents = append(stagedEvents, fmt.Sprintf("%s webhook: coalescing %s in %s (%d file(s), refreshing Plex in %ds)", source, g.key.dir, g.key.sec.Title, fc, debounce))
		}
	}
	err = w.persistArrTriggersLocked()
	if err != nil {
		// Roll back in-memory triggers atomically, preserving original in-flight pointers.
		for id, prev := range prevTriggers {
			if prev == nil {
				delete(w.arrTriggers, id)
			} else {
				*prev.ptr = prev.val
				w.arrTriggers[id] = prev.ptr
			}
		}
		w.arrMu.Unlock()
		return ArrSubmitResult{}, err
	}
	w.arrMu.Unlock()
	for _, ev := range stagedEvents {
		w.db.AddEventUser(w.rec.ID, "info", "webhook", actor, ev)
	}
	w.bumpVersion(false)
	w.wakeArr()

	return ArrSubmitResult{
		Accepted:  true,
		Coalesced: anyCoalesced,
		Triggers:  out,
	}, nil
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if strings.EqualFold(s, target) {
			return true
		}
	}
	return false
}

// ListPendingArrTriggers returns a sorted snapshot of active/debouncing Arr triggers.
func (w *ServerWorker) ListPendingArrTriggers() []PendingArrTrigger {
	w.arrMu.Lock()
	defer w.arrMu.Unlock()
	if len(w.arrTriggers) == 0 {
		return []PendingArrTrigger{}
	}
	out := make([]PendingArrTrigger, 0, len(w.arrTriggers))
	for _, tr := range w.arrTriggers {
		cp := *tr
		cp.files = nil
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].FiresAt != out[j].FiresAt {
			return out[i].FiresAt < out[j].FiresAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// FlushArrTriggers immediately fires all pending debounced Arr triggers without waiting for countdown.
func (w *ServerWorker) FlushArrTriggers() int {
	now := time.Now().Unix()
	flushed := 0
	w.arrMu.Lock()
	for _, tr := range w.arrTriggers {
		if tr.State == "debouncing" {
			tr.FiresAt = now
			flushed++
		}
	}
	if flushed > 0 {
		w.persistArrOrReportLocked()
	}
	w.arrMu.Unlock()
	if flushed > 0 {
		w.bumpVersion(false)
		w.wakeArr()
	}
	return flushed
}

func (w *ServerWorker) wakeArr() {
	select {
	case w.arrWakeCh <- struct{}{}:
	default:
	}
}

func (w *ServerWorker) arrLoop() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-w.stopCh:
			return
		case <-w.arrWakeCh:
			w.processReadyArrTriggers()
		case <-ticker.C:
			w.processReadyArrTriggers()
		}
	}
}

func (w *ServerWorker) processReadyArrTriggers() {
	now := time.Now().Unix()
	var ready []*PendingArrTrigger
	w.arrMu.Lock()
	slots := 2
	for _, tr := range w.arrTriggers {
		if tr.State != "debouncing" {
			slots--
		}
	}
	for _, tr := range w.arrTriggers {
		if len(ready) >= slots {
			break
		}
		if tr.State == "debouncing" && now >= tr.FiresAt {
			tr.State = "refreshing_plex"
			ready = append(ready, tr)
		}
	}
	w.arrMu.Unlock()

	for _, tr := range ready {
		w.bumpVersion(false)
		w.work.Go(func() { w.executeArrTrigger(tr) })
	}
}

func (w *ServerWorker) executeArrTrigger(tr *PendingArrTrigger) {
	ctx, cancel := context.WithTimeout(w.ctx, 3*time.Minute)
	defer cancel()

	cfg := w.getCfgSnapshot()
	if !slices.Contains(cfg.EnabledLibraries, tr.Library) {
		w.removeArrTrigger(tr)
		return
	}
	locked, busy := lockArrFiles(w.demoFileConfig(cfg), tr.files)
	if len(locked) != 0 {
		defer w.NotifyUploads()
	}
	for _, entry := range locked {
		defer entry.file.Close()
	}

	// A coalesced season can contain both finished imports and files still
	// being written. Only inspect the stable subset, keeping the rest durable.
	deferred := make(map[string]struct{})
	reason := "Waiting for local file stability"
	if busy {
		reason = "Imported file is still locked"
	}
	if !w.demoMode && !cfg.DryRun {
		for file := range tr.files {
			if !isPrimaryMediaFile(file) {
				continue
			}
			if mapping, _ := uploadMapping(cfg.Uploads, normalizeArrPath(file, cfg.PathMappings)); mapping == nil {
				continue
			}
			entry, ok := locked[file]
			if !ok {
				deferred[file] = struct{}{}
				continue
			}
			stable, err := w.db.StableImport(w.rec.ID, entry.local, uploadIdentity(entry.info), time.Now().Unix(), int64(cfg.Uploads.StabilityWindow()))
			if err != nil {
				w.retryArrTrigger(tr, "Could not save local file observation")
				return
			}
			if !stable {
				delete(locked, file)
				deferred[file] = struct{}{}
			}
		}
	}
	if len(deferred) > 0 && len(locked) == 0 {
		if !busy && w.replacedImportBatch(ctx, cfg, tr, deferred) {
			w.db.AddEventUser(w.rec.ID, "info", "webhook", tr.Actor, fmt.Sprintf("Retired %d superseded import path(s) after verified replacement: %s", len(deferred), tr.Dir))
			w.removeArrTrigger(tr)
			return
		}
		w.retryArrTrigger(tr, reason)
		return
	}
	fileWord := "files"
	if tr.FileCount == 1 {
		fileWord = "file"
	}

	if err := w.refreshArrPath(ctx, tr); err != nil {
		w.db.AddEventUser(w.rec.ID, "error", "webhook", tr.Actor, fmt.Sprintf("%s auto-scan: Plex refresh failed for %s (%s): %v", tr.Source, tr.Library, tr.Dir, err))
		w.retryArrTrigger(tr, "Plex library refresh failed")
		return
	}

	w.arrMu.Lock()
	if cur := w.arrTriggers[tr.ID]; cur == tr {
		cur.State = "syncing"
	}
	w.arrMu.Unlock()
	w.bumpVersion(false)

	// Wait for Plex to pick up the newly imported files (minimum pickup wait, plus brief settle if Plex is actively scanning)
	pickupWait := time.Duration(cfg.WebhookPickupWaitSeconds) * time.Second
	if pickupWait < 2*time.Second {
		pickupWait = 2 * time.Second
	}
	select {
	case <-w.stopCh:
		return
	case <-time.After(pickupWait):
	}

	// Targeted sync of this single library section so newly picked up items appear in Sweeparr immediately
	sections, err := w.adapter.Sections(ctx)
	if err != nil {
		w.db.AddEventUser(w.rec.ID, "warning", "webhook", tr.Actor, fmt.Sprintf("%s auto-scan: failed to list libraries after refresh: %v", tr.Source, err))
		w.retryArrTrigger(tr, "Could not list Plex libraries after refresh")
		return
	}

	var targetSec *media.Section
	for i := range sections {
		if sections[i].Key == tr.SectionKey || strings.EqualFold(sections[i].Title, tr.Library) {
			targetSec = &sections[i]
			break
		}
	}
	if targetSec == nil {
		w.retryArrTrigger(tr, "Plex library is not available after refresh")
		return
	}

	disabledMap := map[string]bool{}
	if cfg.RespectPlexLibrarySettings {
		if dis, err := w.adapter.LibraryDisabledCaps(ctx, targetSec.Key); err == nil {
			for _, c := range dis {
				disabledMap[c] = true
			}
		}
	}

	pageSize := cfg.BulkPageSize
	if pageSize <= 0 {
		pageSize = 200
	}
	start := 0
	var syncedItems []db.MediaItem
	pendingPaths := map[string]bool{}
	for file := range tr.files {
		if _, wait := deferred[file]; !wait && isPrimaryMediaFile(file) {
			pendingPaths[file] = true
		}
	}
	recent, targeted := w.adapter.(interface {
		ListRecentSectionItems(context.Context, media.Section, int, int) ([]db.MediaItem, int, error)
	})
	targeted = targeted && len(pendingPaths) > 0
	defer func() { w.NotifyCatalogChanged(); w.wake() }()
	// A replacement may retain an old Plex rating key and not appear in the
	// recent window. Resolve previously seen paths before paging Plex.
	if targeted && tr.attempts > 0 {
		keys, err := w.db.ImportRatingKeys(w.rec.ID, targetSec.Title, pendingPaths)
		if err != nil {
			w.retryArrTrigger(tr, "Could not look up local Plex paths")
			return
		}
		for _, key := range keys {
			item, err := w.inspectItem(ctx, key, targetSec.Title, media.InspectOptions{VerifyChapters: false})
			if err != nil || item == nil {
				continue
			}
			matched := false
			for _, part := range item.FileParts {
				p := normalizeArrPath(part.Path, nil)
				if pendingPaths[p] {
					delete(pendingPaths, p)
					matched = true
				}
			}
			if matched {
				item.Status, item.Missing = evaluateItemStatus(*item, cfg, w.db.GetDisabledCapsMap(w.rec.ID)[targetSec.Title], w.db.GetCapModesMap(w.rec.ID)[targetSec.Title])
				if err := w.storeEnabledItems([]db.MediaItem{*item}); err != nil {
					w.retryArrTrigger(tr, "Could not update cached Plex item")
					return
				}
				syncedItems = append(syncedItems, *item)
			}
		}
	}
	for !targeted || len(pendingPaths) > 0 {
		var batch []db.MediaItem
		var total int
		var err error
		if targeted {
			batch, total, err = recent.ListRecentSectionItems(ctx, *targetSec, start, pageSize)
		} else {
			batch, total, err = w.adapter.ListSectionItems(ctx, *targetSec, start, pageSize)
		}
		if err != nil {
			w.retryArrTrigger(tr, fmt.Sprintf("Could not read the refreshed Plex catalog: %v", err))
			return
		}
		if len(batch) == 0 {
			break
		}
		start += len(batch)
		if targeted {
			matched := batch[:0]
			for _, candidate := range batch {
				for _, part := range candidate.FileParts {
					if !pendingPaths[normalizeArrPath(part.Path, nil)] {
						continue
					}
					item, err := w.inspectItem(ctx, candidate.RatingKey, targetSec.Title, media.InspectOptions{VerifyChapters: false})
					if err != nil || item == nil {
						w.retryArrTrigger(tr, fmt.Sprintf("Could not verify refreshed Plex item %s: %v", candidate.RatingKey, err))
						return
					}
					matched = append(matched, *item)
					for _, file := range item.FileParts {
						delete(pendingPaths, normalizeArrPath(file.Path, nil))
					}
					break
				}
			}
			batch = matched
		}
		modes := w.db.GetCapModesMap(w.rec.ID)[targetSec.Title]
		disabled := make([]string, 0, len(disabledMap))
		for capability := range disabledMap {
			disabled = append(disabled, capability)
		}
		for i := range batch {
			batch[i].Status, batch[i].Missing = evaluateItemStatus(batch[i], cfg, disabled, modes)
		}
		if err := w.storeEnabledItems(batch); err != nil {
			w.retryArrTrigger(tr, "Could not store the refreshed Plex catalog")
			return
		}
		syncedItems = append(syncedItems, batch...)
		if (total > 0 && start >= total) || (targeted && (len(pendingPaths) == 0 || start >= 2*pageSize)) {
			break
		}
	}

	// Match incomplete items that belong to this import batch (by title, folder name, or recently added timestamp)
	folderBase := strings.ToLower(path.Base(strings.TrimRight(tr.Dir, "/")))
	parentBase := strings.ToLower(path.Base(path.Dir(strings.TrimRight(tr.Dir, "/"))))
	cutoffTs := tr.FirstSeenAt - 180

	keysToQueue := make([]string, 0)
	pickedUp := map[string]bool{}
	for _, it := range syncedItems {
		waiting := false
		for _, part := range it.FileParts {
			file := normalizeArrPath(part.Path, nil)
			if _, wait := deferred[file]; wait {
				waiting = true
				continue
			}
			if entry, ok := locked[file]; ok && (entry.info.Size() <= 0 || part.Size != entry.info.Size()) {
				deferred[file] = struct{}{}
				delete(locked, file)
				waiting = true
				reason = "Waiting for matching Plex and local sizes"
				continue
			}
			pickedUp[file] = true
		}
		if it.Skipped {
			continue
		}
		exactImport, registered, err := w.registerUploads(it, locked, cfg.Uploads)
		if err != nil {
			w.retryArrTrigger(tr, fmt.Sprintf("Upload registration for %s: %v", it.Key, err))
			return
		}
		if registered > 0 && w.uploadNeedsAnalysis(it, cfg) {
			keysToQueue = append(keysToQueue, it.Key)
			continue
		}
		if waiting || it.Status == "complete" || len(it.Missing) == 0 {
			continue
		}
		matched := exactImport || it.AddedAt >= cutoffTs
		if !matched {
			hay := strings.ToLower(it.GrandparentTitle + " " + it.ParentTitle + " " + it.Title)
			for _, tt := range tr.Titles {
				if tt != "" && strings.Contains(hay, strings.ToLower(tt)) {
					matched = true
					break
				}
			}
		}
		if !matched && folderBase != "" && folderBase != "." && folderBase != "/" {
			hay := strings.ToLower(it.GrandparentTitle + " " + it.ParentTitle + " " + it.Title)
			if strings.Contains(hay, folderBase) || (parentBase != "" && parentBase != "." && parentBase != "/" && strings.Contains(hay, parentBase)) {
				matched = true
			}
		}
		if matched && (!exactImport || w.uploadNeedsAnalysis(it, cfg)) {
			keysToQueue = append(keysToQueue, it.Key)
		}
	}

	queued := 0
	if len(keysToQueue) > 0 {
		reason := fmt.Sprintf("auto-scan (%d %s)", tr.FileCount, fileWord)
		var err error
		queued, err = w.db.EnqueueKeysBy(w.rec.ID, keysToQueue, cfg.WebhookPrioritizeTop, tr.Source, reason)
		if err != nil {
			w.retryArrTrigger(tr, "Could not queue imported media for analysis")
			return
		}
	}
	for file := range tr.files {
		if _, wait := deferred[file]; !wait && isPrimaryMediaFile(file) && !pickedUp[file] {
			deferred[file] = struct{}{}
			reason = "Waiting for Plex to import the exact local media file"
		}
	}
	if len(deferred) > 0 {
		w.arrMu.Lock()
		if w.arrTriggers[tr.ID] == tr {
			// A successful sibling may leave local storage after verification.
			// Never require that sibling to reappear to finish this batch.
			if len(deferred) < len(tr.files) {
				tr.attempts = 0
				tr.RefreshRequested = false
			}
			tr.files, tr.FileCount = deferred, len(deferred)
		}
		w.arrMu.Unlock()
		w.retryArrTrigger(tr, reason)
		return
	}

	w.db.AddEventUser(w.rec.ID, "info", "webhook", tr.Actor, fmt.Sprintf("%s auto-scan complete: %s (%s) — queued %d item(s) for capability analysis", tr.Source, tr.Library, tr.Dir, queued))
	w.removeArrTrigger(tr)
	w.bumpVersion(true)
	w.wake()
}

func (w *ServerWorker) refreshArrPath(ctx context.Context, tr *PendingArrTrigger) error {
	w.arrMu.Lock()
	requested := tr.RefreshRequested
	w.arrMu.Unlock()
	if requested {
		return nil
	}
	w.db.AddEventUser(w.rec.ID, "info", "webhook", tr.Actor, fmt.Sprintf("%s auto-scan: requesting targeted Plex refresh for %s (%s)", tr.Source, tr.Library, tr.Dir))
	if err := w.adapter.RefreshSectionPath(ctx, tr.SectionKey, tr.Dir); err != nil {
		return err
	}
	w.arrMu.Lock()
	defer w.arrMu.Unlock()
	tr.RefreshRequested = true
	return w.persistArrTriggersLocked()
}

func isPrimaryMediaFile(file string) bool {
	switch strings.ToLower(path.Ext(file)) {
	case ".srt", ".ass", ".ssa", ".sub", ".vtt", ".nfo":
		return false
	}
	return isMediaFilePath(file)
}

func (w *ServerWorker) retryArrTrigger(tr *PendingArrTrigger, reason string) {
	w.arrMu.Lock()
	if w.arrTriggers[tr.ID] != tr || w.ctx.Err() != nil {
		w.arrMu.Unlock()
		return
	}
	stability := reason == "Waiting for local file stability" || reason == "Imported file is still locked"
	if tr.WaitingFor == "stability" && !stability {
		// Give Plex a fresh pickup window after a long transfer.
		tr.attempts = 0
	}
	tr.WaitingFor = "plex"
	if stability {
		tr.WaitingFor = "stability"
		tr.RefreshRequested = false
	}
	tr.attempts++
	attempt := tr.attempts
	if attempt >= 8 {
		// Keep the durable path even when Plex was unavailable for a long time.
		tr.State = "debouncing"
		tr.RefreshRequested = false
		delay := time.Duration(min(attempt-7, 6)) * 10 * time.Minute
		if tr.WaitingFor == "stability" {
			delay = time.Duration(min(attempt-7, 5)) * time.Minute
		}
		tr.FiresAt = time.Now().Add(delay).Unix()
	} else {
		tr.State = "debouncing"
		tr.FiresAt = time.Now().Add(time.Duration(min(5<<uint(attempt-1), 60)) * time.Second).Unix()
	}
	w.persistArrOrReportLocked()
	w.arrMu.Unlock()
	if attempt == 8 {
		w.db.AddEventUser(w.rec.ID, "warning", "webhook", tr.Actor, reason+"; retained for background reconciliation: "+tr.Dir)
	} else if attempt < 8 {
		w.db.AddEventUser(w.rec.ID, "warning", "webhook", tr.Actor, fmt.Sprintf("%s; import retry %d/8 scheduled", reason, attempt))
	}
	w.bumpVersion(false)
}

func (w *ServerWorker) removeArrTrigger(tr *PendingArrTrigger) {
	w.arrMu.Lock()
	if w.arrTriggers[tr.ID] == tr {
		delete(w.arrTriggers, tr.ID)
		w.persistArrOrReportLocked()
	}
	w.arrMu.Unlock()
	w.bumpVersion(false)
}
