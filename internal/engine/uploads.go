package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
	"github.com/fabsau/sweeparr/internal/upload"
	"golang.org/x/sys/unix"
)

type activeUpload struct {
	Phase      string `json:"phase,omitempty"`
	Account    string `json:"account,omitempty"`
	ID         int64  `json:"id"`
	Title      string `json:"title"`
	Kind       string `json:"kind"`
	TotalBytes int64  `json:"total_bytes"`
	upload.Progress
}

func (w *ServerWorker) uploadPhase(id int64, phase string) {
	w.mu.Lock()
	if w.uploadActive != nil && w.uploadActive.ID == id {
		next := *w.uploadActive
		next.Phase = phase
		w.uploadActive = &next
	}
	w.mu.Unlock()
	w.bumpVersion(false)
}

func (w *ServerWorker) UploadEnabled() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.cfg.Uploads != nil && w.cfg.Uploads.Enabled
}

func (w *ServerWorker) UploadState() map[string]any {
	w.mu.RLock()
	enabled := w.cfg.Uploads != nil && w.cfg.Uploads.Enabled
	paused := w.uploadPaused
	active := w.uploadActive
	backfill := w.uploadBackfill
	accountVersion := w.accountVersion
	w.mu.RUnlock()
	result := map[string]any{"enabled": enabled, "demo": w.demoMode, "paused": paused, "backfill": backfill}
	result["accounts_version"] = accountVersion
	if enabled || w.demoMode {
		result["summary"] = w.db.UploadSummary(w.rec.ID)
		result["active"] = active
	}
	return result
}

func uploadPauseKey(serverID string) string { return "uploads_paused:" + serverID }

func (w *ServerWorker) PauseUploads(paused bool) error {
	w.mu.Lock()
	value := "false"
	if paused {
		value = "true"
	}
	err := w.db.SetAppSetting(uploadPauseKey(w.rec.ID), value)
	if err == nil {
		w.uploadPaused = paused
	}
	w.mu.Unlock()
	if err == nil {
		w.NotifyUploads()
		w.bumpVersion(false)
	}
	return err
}

func (w *ServerWorker) NotifyUploads() {
	if w.uploadWake == nil {
		return
	}
	select {
	case w.uploadWake <- struct{}{}:
	default:
	}
}

func uploadMapping(cfg *config.UploadConfig, filename string) (*config.UploadMapping, string) {
	if cfg == nil || !cfg.Enabled || !filepath.IsAbs(filename) || config.HasControlChars(filename) {
		return nil, ""
	}
	if filename == cfg.StagingDir || strings.HasPrefix(filename, cfg.StagingDir+string(filepath.Separator)) {
		return nil, ""
	}
	var selected *config.UploadMapping
	var relative string
	for i := range cfg.Mappings {
		m := &cfg.Mappings[i]
		r, err := filepath.Rel(m.Source, filename)
		if err != nil || r == "." || !filepath.IsLocal(r) || (selected != nil && len(selected.Source) >= len(m.Source)) {
			continue
		}
		selected, relative = m, filepath.ToSlash(r)
	}
	if selected == nil || strings.ContainsAny(relative, `:\`) {
		return nil, ""
	}
	for _, pattern := range selected.Exclude {
		matchesPath := matchUploadPattern(pattern, relative)
		matchesName := matchUploadPattern(pattern, path.Base(relative))
		if matchesPath || matchesName {
			return nil, ""
		}
	}
	return selected, relative
}

func lockUploadFile(source, relative string) (*os.File, os.FileInfo, error) {
	root, err := os.OpenRoot(source)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	file, err := root.OpenFile(relative, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Size() == 0) {
		err = errors.New("source must be a non-empty regular file")
	}
	if err == nil {
		err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	}
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

func uploadIdentity(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%d:%d", stat.Dev, stat.Ino, info.Size(), info.ModTime().UnixNano())
}

type arrFileLock struct {
	local string
	file  *os.File
	info  os.FileInfo
}

func lockArrFiles(cfg config.ScannerConfig, files map[string]struct{}) (map[string]arrFileLock, bool) {
	if cfg.Uploads == nil || !cfg.Uploads.Enabled || cfg.DryRun {
		return nil, false
	}
	locked := map[string]arrFileLock{}
	busy := false
	for mediaPath := range files {
		if !isPrimaryMediaFile(mediaPath) {
			continue
		}
		localPath := normalizeArrPath(mediaPath, cfg.PathMappings)
		mapping, relative := uploadMapping(cfg.Uploads, localPath)
		if mapping == nil {
			continue
		}
		file, info, err := lockUploadFile(mapping.Source, relative)
		if err == nil {
			locked[mediaPath] = arrFileLock{local: localPath, file: file, info: info}
		} else if !errors.Is(err, os.ErrNotExist) {
			busy = true
		}
	}
	return locked, busy
}

func (w *ServerWorker) registerUploads(item db.MediaItem, locks map[string]arrFileLock, cfg *config.UploadConfig) (bool, int, error) {
	if w.demoMode {
		if w.registerDemoUpload(item) {
			return true, 1, nil
		}
		return true, 0, nil
	}

	matched, addedCount := false, 0
	for _, part := range item.FileParts {
		locked, ok := locks[filepath.ToSlash(filepath.Clean(part.Path))]
		if !ok {
			continue
		}
		matched = true
		now, err := locked.file.Stat()
		if err != nil || uploadIdentity(now) != uploadIdentity(locked.info) {
			return matched, addedCount, errSourceChanged
		}
		if now.Size() <= 0 || part.Size != now.Size() {
			return matched, addedCount, fmt.Errorf("waiting for matching Plex and local sizes (%d and %d bytes)", part.Size, now.Size())
		}
		status := "waiting_scan"
		mapping, _ := uploadMapping(cfg, locked.local)
		if mapping != nil && mapping.AnalysisMode == "none" {
			status = "queued"
		}
		observedAt := w.now()
		ageOrigin := now.ModTime()
		if ageOrigin.After(observedAt) {
			ageOrigin = observedAt
		}
		j := db.UploadJob{
			ItemKey: item.Key, Title: item.Title, Library: item.Library, Status: status,
			Path: locked.local, Identity: uploadIdentity(now), Bytes: now.Size(),
			NextAt: ageOrigin.Add(time.Duration(cfg.MinAgeSeconds) * time.Second).Unix(),
		}
		added, err := w.db.AddUpload(w.rec.ID, j)
		if err != nil {
			w.db.AddEvent(w.rec.ID, "error", "upload", "Could not register upload for "+item.Title)
			return matched, addedCount, err
		} else if added {
			if status == "waiting_scan" {
				if err := w.db.ReconcileVersion(w.rec.ID, j); err != nil {
					return matched, addedCount, err
				}
			}
			addedCount++
			w.db.AddEvent(w.rec.ID, "info", "upload", "Registered upload for "+item.Title)
		}
	}
	return matched, addedCount, nil
}

func (w *ServerWorker) lockUploadsForAnalysis(item *db.MediaItem, cfg config.ScannerConfig) ([]db.UploadJob, []*os.File, error) {
	if w.demoMode || cfg.DryRun || cfg.Uploads == nil || !cfg.Uploads.Enabled {
		return nil, nil, nil
	}
	jobs, err := w.db.UploadsForScan(w.rec.ID, item.Key)
	if err != nil {
		return nil, nil, err
	}
	locked := make([]*os.File, 0, len(jobs))
	verified := make([]db.UploadJob, 0, len(jobs))
	for _, j := range jobs {
		mapping, relative := uploadMapping(cfg.Uploads, j.Path)
		if mapping == nil {
			_ = w.db.UpdateUpload(w.rec.ID, j.ID, "failed", "Source mapping changed", 0)
			continue
		}
		file, info, err := lockUploadFile(mapping.Source, relative)
		if errors.Is(err, os.ErrNotExist) {
			if w.supersededVersion(w.ctx, cfg, item, j) {
				_ = w.db.UpdateUpload(w.rec.ID, j.ID, "no_transfer", "Local version removed. Arr manages a different Plex file", 0)
			} else {
				_ = w.db.UpdateUpload(w.rec.ID, j.ID, "failed", "Imported file is no longer on the local mount", 0)
			}
			continue
		}
		if err != nil {
			for _, f := range locked {
				_ = f.Close()
			}
			return nil, nil, err
		}
		if uploadIdentity(info) != j.Identity {
			_ = file.Close()
			_ = w.db.UpdateUpload(w.rec.ID, j.ID, "failed", "Imported file changed before analysis", 0)
			continue
		}
		verified = append(verified, j)
		locked = append(locked, file)
	}
	return verified, locked, nil
}

func (w *ServerWorker) uploadsAfterAnalysis(item *db.MediaItem, cfg config.ScannerConfig, jobs []db.UploadJob, files []*os.File) {
	if cfg.DryRun || item == nil || item.Status != "complete" || len(item.Missing) != 0 {
		return
	}
	if w.demoMode {
		if item != nil && item.Status == "complete" {
			waiting, _ := w.db.UploadsForScan(w.rec.ID, item.Key)
			for _, job := range waiting {
				_ = w.db.SetUploadScanReady(w.rec.ID, job.ID, "")
			}
			w.NotifyUploads()
		}
		return
	}

	parts := make(map[string]bool, len(item.FileParts))
	for _, part := range item.FileParts {
		parts[normalizeArrPath(part.Path, cfg.PathMappings)] = true
	}
	for i, job := range jobs {
		if i >= len(files) {
			_ = w.db.UpdateUpload(w.rec.ID, job.ID, "failed", "Analysis file verification is unavailable", 0)
			continue
		}
		info, err := files[i].Stat()
		if err == nil && parts[job.Path] && uploadIdentity(info) == job.Identity &&
			verifiedCurrentPart(item, cfg, job.Path, info) {
			if err := w.db.SetUploadScanReady(w.rec.ID, job.ID, item.FileParts[0].Key); err != nil {
				w.db.AddEvent(w.rec.ID, "error", "upload", "Could not mark verified analysis ready for transfer")
			}
		} else {
			_ = w.db.UpdateUpload(w.rec.ID, job.ID, "failed", "Scanned media no longer matches the imported file", 0)
		}
	}
}

func verifiedCurrentPart(item *db.MediaItem, cfg config.ScannerConfig, filename string, info os.FileInfo) bool {
	// Plex exposes several capabilities at the metadata-item level. A result cannot
	// prove which file supplied them when there are multiple editions or parts.
	if len(item.FileParts) != 1 {
		return false
	}
	part := item.FileParts[0]
	if part.Key == "" || normalizeArrPath(part.Path, cfg.PathMappings) != filename || part.Size != info.Size() {
		return false
	}
	current, err := os.Lstat(filename)
	return err == nil && os.SameFile(info, current) && uploadIdentity(current) == uploadIdentity(info)
}

func (w *ServerWorker) uploadLoop() {
	cfg := w.getCfgSnapshot().Uploads
	ctx := w.ctx
	_ = w.db.RecoverUploads(w.rec.ID)
	restore, cancel := context.WithTimeout(ctx, 5*time.Second)
	if err := w.restoreRcloneBandwidth(restore, cfg); err != nil {
		w.db.AddEvent(w.rec.ID, "warning", "upload", "Could not restore saved rclone bandwidth state; check the configured rclone service")
	}
	cancel()
	w.releaseImportOnlyUploads(cfg)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	nextScheduleCheck := time.Time{}
	nextReconcile := time.Time{}
	sourceChecks := map[string]time.Time{}
	draining := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-w.uploadWake:
		}
		cfg = w.getCfgSnapshot().Uploads
		if cfg == nil || !cfg.Enabled {
			ticker.Stop()
			select {
			case <-ctx.Done():
				return
			case <-w.uploadWake:
			}
			ticker.Reset(5 * time.Second)
			continue
		}
		now := time.Now()
		if !cfg.WebhookOnly && !now.Before(nextReconcile) {
			w.startReconciliation()
			nextReconcile = now.Add(10 * time.Minute)
		}
		if len(cfg.Maintenance) > 0 && !now.Before(nextScheduleCheck) {
			w.scheduleUploadMaintenance(cfg, now)
			nextScheduleCheck = now.Add(time.Minute)
		}

		for ctx.Err() == nil {
			cfg = w.getCfgSnapshot().Uploads
			if cfg == nil || !cfg.Enabled {
				break
			}
			w.mu.RLock()
			paused := w.uploadPaused
			w.mu.RUnlock()
			outsideHours := cfg.Hours != nil && !inQuietHours(cfg.Hours.From, cfg.Hours.Until, time.Now().Hour())
			if paused || outsideHours || w.getCfgSnapshot().DryRun {
				break
			}
			j, err := w.db.AcquireUploadForSources(w.rec.ID, w.eligibleUploadSources(cfg, time.Now(), sourceChecks, draining))
			if err != nil {
				if !errors.Is(err, db.ErrNotFound) {
					w.db.AddEvent(w.rec.ID, "error", "upload", "Could not read the upload queue")
				}
				break
			}
			w.runUpload(ctx, cfg, j)
		}
	}
}

func (w *ServerWorker) activeStreamLimits(cfg *config.UploadConfig) config.UploadRate {
	if cfg == nil {
		return config.UploadRate{}
	}
	w.mu.RLock()
	count, known := 0, w.connected && w.sessionsKnown
	for _, session := range w.sessions {
		if !strings.EqualFold(session.State, "paused") && (!cfg.IgnoreLocalStreams || !session.Local) {
			count++
		}
	}
	w.mu.RUnlock()
	var rate config.UploadRate
	for _, tier := range cfg.StreamLimits {
		if known && count < tier.Streams {
			break
		}
		rate = tier
	}
	return rate
}

type rateQuotaWait struct {
	until        time.Time
	reason, pool string
}

func (e rateQuotaWait) Error() string { return "rclone accounts waiting for cooldown: " + e.reason }

func (w *ServerWorker) runUpload(ctx context.Context, cfg *config.UploadConfig, j db.UploadJob) {
	defer func() { //nolint:contextcheck // cleanup uses detached timeout when parent context is canceled
		restore, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := w.restoreRcloneBandwidth(restore, cfg); err != nil {
			w.db.AddEvent(w.rec.ID, "warning", "upload", "Could not restore the rclone bandwidth baseline; saved state will be reconciled on restart")
		}
	}()
	w.mu.Lock()
	w.uploadActive = &activeUpload{ID: j.ID, Title: j.Title, Kind: j.Kind, TotalBytes: j.Bytes}
	w.mu.Unlock()
	w.bumpVersion(true)
	var err error
	if j.Kind == "upload" {
		err = w.sendUpload(ctx, cfg, j)
	} else {
		err = w.performUploadMaintenance(ctx, cfg, j)
	}
	if err == nil && j.Kind == "upload" {
		if mapping, _ := uploadMapping(cfg, j.Path); mapping != nil && mapping.AfterUploadTask != "" {
			if _, queueErr := w.QueueUploadMaintenance(mapping.AfterUploadTask); queueErr != nil {
				w.db.AddEvent(w.rec.ID, "warning", "upload", "Upload succeeded but the follow-up task could not be queued")
			}
		}
	}
	status, message, next := "uploaded", "", int64(0)
	if err != nil {
		status, message = "failed", err.Error()
		var quota rateQuotaWait
		if errors.Is(err, errTransferIntervention) {
			status, next = "failed", 0
		} else if errors.Is(err, errDestinationConflict) {
			status, next = "failed", 0
		} else if errors.Is(err, errAnalysisPaused) {
			status, next = "retry", time.Now().Add(time.Minute).Unix()
		} else if errors.Is(err, errAnalysisRequired) {
			status, next = "waiting_scan", 0
		} else if errors.As(err, &quota) {
			status, next = "retry", quota.until.Unix()
		} else if ctx.Err() != nil {
			status, next = "retry", time.Now().Add(time.Minute).Unix()
		} else if j.Attempts < cfg.MaxAttempts && !errors.Is(err, errSourceChanged) {
			wait := time.Duration(1<<min(j.Attempts, 7)) * time.Minute
			status, next = "retry", time.Now().Add(wait).Unix()
		}
		w.db.AddEvent(w.rec.ID, "warning", "upload", fmt.Sprintf("%s: %s (%s)", j.Title, message, status))
	} else if j.Kind == "move" {
		status = "no_transfer"
		message = "No eligible files were moved"
		if execution, loadErr := w.db.GetUploadExecution(w.rec.ID, j.ID); loadErr == nil && execution != nil && execution.Next > 0 && !j.Task.DryRun {
			status = "uploaded"
			message = fmt.Sprintf("Moved %d file(s)", execution.Next)
		}
		if status != "no_transfer" {
			w.db.AddEvent(w.rec.ID, "info", "upload", j.Title+": "+message)
		}
	} else {
		message := "Uploaded "
		if j.Kind != "upload" {
			message = "Completed maintenance job "
		}
		w.db.AddEvent(w.rec.ID, "info", "upload", message+j.Title)
	}
	var accountWait rateQuotaWait
	if errors.As(err, &accountWait) {
		if saveErr := w.db.DeferUploadAccount(w.rec.ID, j.ID, accountWait.pool, message, next); saveErr != nil {
			w.db.AddEvent(w.rec.ID, "error", "upload", "Could not save the account retry deadline")
		}
	} else if errors.Is(err, errSourceChanged) || errors.Is(err, errTransferIntervention) {
		_ = w.db.InvalidateUpload(w.rec.ID, j.ID, message)
	} else {
		_ = w.db.UpdateUpload(w.rec.ID, j.ID, status, message, next)
	}
	w.mu.Lock()
	w.uploadActive = nil
	w.mu.Unlock()
	w.bumpVersion(true)
}

var errSourceChanged = errors.New("local file changed or is no longer on the configured mount")

var errDestinationConflict = errors.New("destination contains different media; resolve the rclone immutable-file conflict before retrying")

var errAnalysisPaused = errors.New("scanner paused; verified transfer deferred")

var errAnalysisRequired = errors.New("waiting for enabled media analysis before upload")

func (w *ServerWorker) authorizeFreshUpload(ctx context.Context, cfg *config.UploadConfig, j db.UploadJob, file *os.File, info os.FileInfo) (*config.UploadMapping, string, error) {
	currentCfg := w.getCfgSnapshot()
	if currentCfg.DryRun {
		return nil, "", errAnalysisPaused
	}
	if currentCfg.Uploads == nil || !currentCfg.Uploads.Enabled {
		return nil, "", errSourceChanged
	}
	effectiveUploads := currentCfg.Uploads
	mapping, relative := uploadMapping(effectiveUploads, j.Path)
	if mapping == nil {
		return nil, "", errSourceChanged
	}
	if mapping.AnalysisMode != "none" && currentCfg.Paused {
		return nil, "", errAnalysisPaused
	}
	curInfo, err := file.Stat()
	if err != nil || uploadIdentity(curInfo) != j.Identity {
		return nil, "", errSourceChanged
	}
	if mapping.AnalysisMode == "none" {
		if j.ItemKey != "" && currentCfg.Arr != nil && currentCfg.Arr.Enabled {
			item, err := w.db.GetItem(w.rec.ID, j.ItemKey)
			if err != nil || item == nil {
				return nil, "", errSourceChanged
			}
			part, ok := matchPart(item, currentCfg, j)
			if !ok {
				return nil, "", errSourceChanged
			}
			if err := w.checkOwner(ctx, currentCfg, item, part); err != nil {
				return nil, "", err
			}
		}
		return mapping, relative, nil
	}
	item, err := w.db.GetItem(w.rec.ID, j.ItemKey)
	if err != nil {
		return nil, "", errors.New("could not verify media analysis readiness")
	}
	if item == nil {
		return nil, "", fmt.Errorf("%w: media is no longer in the Plex catalog", errSourceChanged)
	}
	part, matched := matchPart(item, currentCfg, j)
	if item.Skipped || (len(item.FileParts) == 1 && (item.Status != "complete" || len(item.Missing) != 0)) || !j.AnalysisVerified || !matched || part.Key != j.VerifiedPartKey {
		if !item.Skipped {
			_, _ = w.db.EnqueueKeysBy(w.rec.ID, []string{j.ItemKey}, false, "system", "upload requires media analysis")
			w.wake()
		}
		return nil, "", errAnalysisRequired
	}
	if len(item.FileParts) == 1 && !verifiedCurrentPart(item, currentCfg, j.Path, curInfo) {
		return nil, "", errSourceChanged
	}
	if item.RatingKey != "" {
		disabled := w.db.GetDisabledCapsMap(w.rec.ID)[item.Library]
		modes := w.db.GetCapModesMap(w.rec.ID)[item.Library]
		inspectOpts := media.InspectOptions{
			VerifyChapters: itemWantsChapters(item.Library, item.Kind, currentCfg, disabled, modes),
		}
		if j.VerifiedPartKey != "" {
			inspectOpts.TargetPartMatcher = func(p db.MediaFilePart) bool {
				return p.Key == j.VerifiedPartKey
			}
		}
		verifyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		fresh, inspectErr := w.inspectItem(verifyCtx, item.RatingKey, item.Library, inspectOpts)
		cancel()
		if inspectErr != nil || fresh == nil || fresh.Key != j.ItemKey || fresh.RatingKey != item.RatingKey {
			w.recordEvidence(j, *item, currentCfg, disabled, modes, nil, nil, false, true, db.AnalysisProgress{}, time.Now().Unix())
			return nil, "", errAnalysisRequired
		}
		part, matched := matchPart(fresh, currentCfg, j)
		if !matched || part.Key != j.VerifiedPartKey {
			w.recordEvidence(j, *item, currentCfg, disabled, modes, nil, nil, false, true, db.AnalysisProgress{}, time.Now().Unix())
			return nil, "", errAnalysisRequired
		}
		if err := w.checkOwner(ctx, currentCfg, fresh, part); err != nil {
			return nil, "", fmt.Errorf("%w: %w", errAnalysisRequired, err)
		}
		fresh, matched = versionView(fresh, part)
		if !matched || !verifiedCurrentPart(fresh, currentCfg, j.Path, curInfo) {
			w.recordEvidence(j, *item, currentCfg, disabled, modes, nil, nil, false, true, db.AnalysisProgress{}, time.Now().Unix())
			return nil, "", errAnalysisRequired
		}
		_, fresh.Missing = evaluateItemStatus(*fresh, currentCfg, disabled, modes)
		observedMissing := slices.Clone(fresh.Missing)
		chapterless := excludeAbsentChapters(ctx, fresh, file)
		omitted := w.optionalResults(fresh, currentCfg, []db.UploadJob{j})
		if len(omitted) != len(fresh.Missing) {
			prior, _ := w.db.AnalysisProgress(w.rec.ID, j.ItemKey, analysisVersion(fresh, []db.UploadJob{j}))
			w.recordEvidence(j, *fresh, currentCfg, disabled, modes, observedMissing, omitted, chapterless, false, prior, time.Now().Unix())
			_ = w.db.MarkItemResult(w.rec.ID, j.ItemKey, "pending", item.Attempts, 0, "analysis evidence missing on pre-upload recheck", fresh.Missing)
			w.wake()
			return nil, "", errAnalysisRequired
		}
	}
	return mapping, relative, nil
}

func (w *ServerWorker) sendUpload(ctx context.Context, cfg *config.UploadConfig, j db.UploadJob) error {
	mapping, relative := uploadMapping(cfg, j.Path)
	execution := j.Execution
	if execution == nil {
		execution = &db.UploadExecution{}
	}
	if execution.Started && execution.Mapping != nil {
		mapping = execution.Mapping
		var relativeErr error
		relative, relativeErr = filepath.Rel(mapping.Source, j.Path)
		if relativeErr != nil || !filepath.IsLocal(relative) || relative == "." {
			return errSourceChanged
		}
		relative = filepath.ToSlash(relative)
	}
	if mapping == nil {
		return errSourceChanged
	}
	if mapping.AnalysisMode != "none" && !execution.Started && w.getCfgSnapshot().Paused {
		return errAnalysisPaused
	}
	pool := mappingAccountPool(*mapping)
	if !execution.Started {
		if _, err := w.selectTransferAccount(cfg, pool, time.Now()); err != nil {
			return err
		}
	}
	file, info, err := lockUploadFile(mapping.Source, relative)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errSourceChanged
		}
		return errors.New("local file is locked or unavailable")
	}
	defer file.Close()
	if uploadIdentity(info) != j.Identity {
		return errSourceChanged
	}
	if !execution.Started {
		var authErr error
		mapping, relative, authErr = w.authorizeFreshUpload(ctx, cfg, j, file, info)
		if authErr != nil {
			return authErr
		}
		pool = mappingAccountPool(*mapping)
	}
	client, err := upload.NewClient(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.StagingDir, 0o700); err != nil {
		return errors.New("private upload staging directory is unavailable")
	}
	stagingInfo, err := os.Lstat(cfg.StagingDir)
	if err != nil || !stagingInfo.IsDir() || stagingInfo.Mode().Perm()&0o077 != 0 {
		return errors.New("upload staging directory must be private")
	}
	stageGroup := w.uploadJobGroup(j)
	group := execution.Group
	staged := stageGroup + ".part"
	stagePath := filepath.Join(cfg.StagingDir, staged)
	fdPath := fmt.Sprintf("/proc/self/fd/%d", file.Fd())
	if err := unix.Linkat(unix.AT_FDCWD, fdPath, unix.AT_FDCWD, stagePath, unix.AT_SYMLINK_FOLLOW); err != nil && !errors.Is(err, os.ErrExist) {
		return errors.New("cannot stage source file: staging must share its filesystem")
	}
	if stagedInfo, err := os.Lstat(stagePath); err != nil || !os.SameFile(info, stagedInfo) {
		return errors.New("staged file does not match the scan")
	}
	retainStage := false
	defer func() { //nolint:contextcheck // cleanup uses detached timeout when parent context is canceled
		if !retainStage {
			_ = os.Remove(stagePath)
		}
	}()
	// A status/progress failure must not leave the remote job reading an
	// unlinked source. Preserve staging if the remote stop cannot be confirmed;
	// the next attempt reconnects using the same stable rclone job group.
	finished := !execution.Started
	defer func() { //nolint:contextcheck // cleanup uses detached timeout when parent context is canceled
		if !finished {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := client.StopGroup(stop, group); err != nil {
				retainStage = true
				w.db.AddEvent(w.rec.ID, "warning", "upload", "Remote transfer stop could not be confirmed; staged file retained for retry")
			}
		}
	}()
	var job upload.Job
	reattached := false
	if execution.Started {
		if group == "" || execution.Account == "" {
			return errors.New("saved upload account is unavailable; stop the remote task before retrying")
		}
		job, err = client.ExclusiveRunning(ctx, group, "sweeparr-"+w.rec.ID+"-")
		if err != nil {
			return err
		}
		finished = job.ID == 0
		if job.ID != 0 {
			reattached = true
			if err := w.rememberTransferAccount(cfg, pool, execution.Account, j, execution); err != nil {
				return err
			}
		} else {
			// No live remote rclone job exists: clear stale Started state and
			// require full fresh authorization against current config/policy/evidence.
			execution.Started = false
			execution.RemoteID, execution.ExecuteID = 0, ""
			var authErr error
			mapping, relative, authErr = w.authorizeFreshUpload(ctx, cfg, j, file, info)
			if authErr != nil {
				return authErr
			}
			pool = mappingAccountPool(*mapping)
		}
	}

	rate := w.activeStreamLimits(cfg).UploadKiBps
	if mapping.Unthrottled {
		rate = 0
	}
	if len(cfg.StreamLimits) != 0 {
		if err := w.reconcileRcloneBandwidth(ctx, client, cfg, rate, false); err != nil {
			return err
		}
	}
	for rotation := 0; rotation <= len(pool.Remotes); rotation++ {
		remote := execution.Account
		if job.ID == 0 {
			if rotation > 0 || reattached {
				var authErr error
				mapping, relative, authErr = w.authorizeFreshUpload(ctx, cfg, j, file, info)
				if authErr != nil {
					return authErr
				}
				pool = mappingAccountPool(*mapping)
				reattached = false
			}
			remote, err = w.selectTransferAccount(cfg, pool, time.Now())
			if err != nil {
				return err
			}
			group = stageGroup + "-" + rand.Text()
			if _, err := client.ExclusiveRunning(ctx, group, "sweeparr-"+w.rec.ID+"-"); err != nil {
				return err
			}
			execution.Group, execution.Started, execution.Mapping = group, true, mapping
			execution.RemoteID, execution.ExecuteID = 0, ""
			if err := w.rememberTransferAccount(cfg, pool, remote, j, execution); err != nil {
				return err
			}
			finished = false
			// Final guard right before remote copy submission in case config switched mid-flight.
			if snap := w.getCfgSnapshot(); snap.DryRun || snap.Uploads == nil || !snap.Uploads.Enabled {
				return errAnalysisPaused
			}
			job, err = client.Start(ctx, cfg.StagingDir, staged, remote, path.Join(mapping.Destination, relative), group, mapping.RcloneOptions)
			if err != nil {
				return err
			}
			execution.RemoteID, execution.ExecuteID = job.ID, job.ExecuteID
			if err := w.db.SaveUploadExecution(w.rec.ID, j.ID, execution); err != nil {
				return errors.New("could not persist the rclone upload handle")
			}
		}
		status, err := w.waitUpload(ctx, client, job, group, j.ID, rate, !mapping.Unthrottled)
		if err != nil {
			return err
		}
		finished = status.Finished
		execution.Started = false
		if err := w.db.SaveUploadExecution(w.rec.ID, j.ID, execution); err != nil {
			return errors.New("could not persist the rclone upload result")
		}
		if status.Success {
			final, err := file.Stat()
			if err != nil || uploadIdentity(final) != j.Identity {
				return errSourceChanged
			}
			if mapping.AnalysisMode == "required" || mapping.VerifiedRemoteMount != "" {
				w.uploadPhase(j.ID, "verifying")
			}
			if mapping.AnalysisMode == "required" && mapping.VerifiedRemoteMount == "" {
				if err := client.VerifyCopy(ctx, remote, path.Join(mapping.Destination, relative), final.Size()); err != nil {
					return err
				}
			}
			if mapping.VerifiedRemoteMount != "" {
				if err := removeVerifiedUpload(ctx, file, info, mapping, relative, cfg.StagingDir, group); err != nil {
					return err
				}
				w.uploadPhase(j.ID, "cleanup")
				cleanEmptyUploadDirectories(mapping.Source, relative, mapping.RemoveEmptyDirDepth)
				return nil
			}
			return nil
		}
		if status.ImmutableConflict() {
			return errDestinationConflict
		}
		failure := upload.ClassifyAccountFailure(status.Error)
		now := time.Now()
		until := time.Time{}
		if failure == nil || failure.Scope == "account" {
			until = w.ruleCooldown(remote, status.Error, mapping.ErrorRules, now)
			if !until.IsZero() {
				failure = &upload.AccountFailure{Scope: "account", Reason: "custom_rule"}
			}
		}
		if failure == nil {
			return errors.New("rclone transfer failed; see the rclone service log")
		}
		if until.IsZero() {
			until = accountCooldown(cfg, failure, now)
		}
		if err := w.blockTransferAccount(cfg, pool, remote, failure, until); err != nil {
			return err
		}
		if failure.Scope != "account" {
			return rateQuotaWait{until: until, reason: failure.Reason, pool: pool.ID}
		}
		job = upload.Job{}
	}
	return errors.New("rclone account rotation exceeded the configured pool")
}

func (w *ServerWorker) uploadJobGroup(job db.UploadJob) string {
	identity := sha256.Sum256([]byte(job.Identity))
	return fmt.Sprintf("sweeparr-%s-%d-%x", w.rec.ID, job.ID, identity[:8])
}

func (w *ServerWorker) waitUpload(ctx context.Context, client *upload.Client, job upload.Job, group string, id, rate int64, throttled bool) (upload.JobStatus, error) {
	pollInterval := 100 * time.Millisecond
	lastProgress := time.Now()
	var lastBytes, lastWork int64
	for {
		status, err := client.Status(ctx, job)
		if err != nil || status.Finished {
			return status, err
		}
		curUploads := w.getCfgSnapshot().Uploads
		if curUploads != nil {
			if current := w.activeStreamLimits(curUploads).UploadKiBps; throttled && current != rate && w.reconcileRcloneBandwidth(ctx, client, curUploads, current, false) == nil {
				rate = current
			}
		}
		if p, err := client.Progress(ctx, group); err == nil {
			if p.Bytes != lastBytes || p.WorkDone() != lastWork {
				lastProgress = time.Now()
				lastBytes = p.Bytes
				lastWork = p.WorkDone()
			}
			w.mu.Lock()
			if w.uploadActive != nil && w.uploadActive.ID == id {
				next := *w.uploadActive
				next.Progress = p
				w.uploadActive = &next
			}
			w.mu.Unlock()
			w.bumpVersion(false)
		}
		// A broken stats endpoint must not disable stall detection while the
		// status endpoint continues reporting an unfinished remote job.
		var timeout int
		if curUploads != nil {
			timeout = curUploads.StallTimeoutSeconds
		}
		if timeout > 0 && time.Since(lastProgress) > time.Duration(timeout)*time.Second {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = client.StopGroup(stop, group) //nolint:contextcheck // detached timeout required to stop remote rclone job after cancellation
			cancel()
			return upload.JobStatus{}, errors.New("rclone transfer stalled; retry scheduled")
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return upload.JobStatus{}, ctx.Err()
		case <-timer.C:
		}
		pollInterval = min(3*time.Second, pollInterval*2)
	}
}
