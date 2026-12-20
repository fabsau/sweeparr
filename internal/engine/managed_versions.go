package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

// The Arr catalog supplies lookup IDs only. Re-read the current relationship
// before trusting a path, including after a queue wait or a release upgrade.
func (w *ServerWorker) checkOwner(ctx context.Context, cfg config.ScannerConfig, item *db.MediaItem, part db.MediaFilePart) error {
	kind := map[string]string{"episode": "sonarr", "movie": "radarr"}[item.Kind]
	instances := map[string]config.ArrInstance{}
	if cfg.Arr != nil && cfg.Arr.Enabled && kind != "" {
		for _, inst := range cfg.Arr.Instances {
			if inst.Enabled && inst.Kind == kind && (inst.Library == "" || strings.EqualFold(inst.Library, item.Library)) {
				instances[inst.Name] = inst
			}
		}
	}
	if len(instances) == 0 {
		if len(item.FileParts) > 1 {
			return errors.New("Multiple Plex versions require a matching Sonarr or Radarr instance")
		}
		return nil
	}
	path := normalizeArrPath(part.Path, nil)
	ids, err := w.db.ArrFileCandidates(w.rec.ID, item.Key, item.Kind, path)
	if err != nil {
		return errors.New("Could not read the Arr catalog")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	unavailable := false
	for _, id := range ids {
		inst, ok := instances[id.InstanceName]
		if !ok {
			continue
		}
		client, err := w.arrClientFor(inst)
		if err != nil {
			unavailable = true
			continue
		}
		raw, size, err := client.ManagedFile(ctx, id.ExternalID)
		if err != nil {
			unavailable = true
			continue
		}
		if size > 0 && size == part.Size && normalizeArrPath(raw, inst.PathMappings) == path {
			return nil
		}
	}
	if unavailable {
		return errors.New("Arr ownership lookup unavailable. Retrying before transfer")
	}
	return errors.New("Waiting for Sonarr or Radarr to confirm this exact path and size")
}

func matchPart(item *db.MediaItem, cfg config.ScannerConfig, job db.UploadJob) (db.MediaFilePart, bool) {
	var match db.MediaFilePart
	for _, p := range item.FileParts {
		if normalizeArrPath(p.Path, cfg.PathMappings) != job.Path {
			continue
		}
		if match.Key != "" || p.Key == "" || p.Size != job.Bytes {
			return db.MediaFilePart{}, false
		}
		match = p
	}
	return match, match.Key != ""
}

// Only a single-file Plex Media entry can describe an independent version.
// Never borrow stream flags or markers from another version of the same title.
func versionView(item *db.MediaItem, part db.MediaFilePart) (*db.MediaItem, bool) {
	if len(item.FileParts) == 1 {
		return item, true
	}
	missing, ok := item.VersionMissing[part.Key]
	if !ok {
		return nil, false
	}
	view := *item
	view.FileParts = []db.MediaFilePart{part}
	view.Parts = []string{part.Key}
	view.Bytes = part.Size
	view.Missing = missing
	return &view, true
}

func (w *ServerWorker) scanVersions(ctx context.Context, item, current *db.MediaItem, cfg config.ScannerConfig, jobs []db.UploadJob, files []*os.File, disabled []string, modes map[string]string, started time.Time) {
	// Keep the entire Plex catalog entry. A complete version can transfer while
	// another version waits for analysis or for a slow Arr instance.
	if err := w.db.UpsertItems(w.rec.ID, []db.MediaItem{*current}); err != nil {
		w.recordScanFailure(item, cfg, "Could not save Plex versions", nil, item.Missing, started)
		return
	}
	wait := ""
	var pending *db.MediaItem
	var pendingJob db.UploadJob
	for n, j := range jobs {
		part, ok := matchPart(current, cfg, j)
		if !ok {
			wait = "Waiting for Plex to match the local version"
			continue
		}
		if err := w.checkOwner(ctx, cfg, current, part); err != nil {
			wait = err.Error()
			continue
		}
		view, ok := versionView(current, part)
		if !ok {
			wait = "Waiting for independent Plex analysis of this media part"
			continue
		}
		info, err := files[n].Stat()
		if err != nil || uploadIdentity(info) != j.Identity || !verifiedCurrentPart(view, cfg, j.Path, info) {
			wait = "Waiting for a stable media file"
			continue
		}
		view.Status, view.Missing = evaluateItemStatus(*view, cfg, disabled, modes)
		chapterless := excludeAbsentChapters(ctx, view, files[n])
		w.recordEvidence(j, *view, cfg, disabled, modes, view.Missing, nil, chapterless, false, db.AnalysisProgress{}, time.Now().Unix())
		if len(view.Missing) > 0 {
			if pending == nil {
				pending = view
				pendingJob = j
			}
			continue
		}
		w.db.AddScanHistory(db.HistoryRow{ServerID: w.rec.ID, ItemKey: item.Key, Title: item.Title, Library: item.Library, Kind: item.Kind, Status: "complete", Detail: "Verified Plex version " + part.Key, Bytes: part.Size, FinishedAt: time.Now().Unix(), QueuedBy: item.QueuedBy, QueuedReason: item.QueuedReason})
		if err := w.db.SetUploadScanReady(w.rec.ID, j.ID, part.Key); err != nil {
			wait = "Could not queue verified version"
		}
	}
	if pending != nil {
		_ = w.db.ReserveParts(w.rec.ID, current.Parts, current.Bytes, cfg.DriveWindowHours)
		w.requestMissing(ctx, item, pending, cfg, []db.UploadJob{pendingJob}, started)
	} else if wait != "" {
		_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", item.Attempts, time.Now().Unix()+300, wait, current.Missing)
	} else {
		_ = w.db.MarkItemResult(w.rec.ID, item.Key, current.Status, item.Attempts, 0, "", current.Missing)
	}
	w.bumpVersion(true)
}

// A missing, superseded local path must not stay in the scan queue forever.
// Retire only the old job, and only after confirming a different managed part.
func (w *ServerWorker) supersededVersion(ctx context.Context, cfg config.ScannerConfig, item *db.MediaItem, j db.UploadJob) bool {
	if len(item.FileParts) < 2 {
		return false
	}
	for _, part := range item.FileParts {
		if part.Size <= 0 || part.Key == "" || normalizeArrPath(part.Path, cfg.PathMappings) == j.Path {
			continue
		}
		if w.checkOwner(ctx, cfg, item, part) == nil {
			return true
		}
	}
	return false
}

// Retire only a wholly superseded pending batch. Missing files alone can
// also mean a disconnected mount or a slow import. Never delete any files.
func (w *ServerWorker) replacedImportBatch(ctx context.Context, cfg config.ScannerConfig, tr *PendingArrTrigger, missing map[string]struct{}) bool {
	if cfg.Arr == nil || !cfg.Arr.Enabled || tr.attempts < 8 || len(missing) == 0 || len(missing) != len(tr.files) || len(missing) > 64 {
		return false
	}
	var owner *config.ArrInstance
	for i := range cfg.Arr.Instances {
		inst := &cfg.Arr.Instances[i]
		if !inst.Enabled || !strings.EqualFold(inst.Kind, tr.Source) || (inst.Library != "" && !strings.EqualFold(inst.Library, tr.Library)) {
			continue
		}
		if owner != nil {
			return false
		}
		owner = inst
	}
	if owner == nil {
		return false
	}
	client, err := w.arrClientFor(*owner)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	history, err := client.FileUpgrades(ctx, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		return false
	}
	for old := range missing {
		local := normalizeArrPath(old, cfg.PathMappings)
		if _, err := os.Lstat(local); !errors.Is(err, os.ErrNotExist) {
			return false
		}
		found := false
		for _, h := range history {
			if normalizeArrPath(h.Path, owner.PathMappings) != old {
				continue
			}
			current, size, err := client.ManagedFile(ctx, h.ContentID)
			if err != nil || size <= 0 || current == "" {
				return false
			}
			next := normalizeArrPath(normalizeArrPath(current, owner.PathMappings), cfg.PathMappings)
			if next == local || !w.db.VerifiedReplacement(w.rec.ID, next, size, max(h.DeletedAt, tr.FirstSeenAt)) {
				return false
			}
			found = true
		}
		if !found {
			return false
		}
	}
	return true
}
