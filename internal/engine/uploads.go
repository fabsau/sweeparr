package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/upload"
	"golang.org/x/sys/unix"
)

type activeUpload struct {
	ID         int64  `json:"id"`
	Title      string `json:"title"`
	Kind       string `json:"kind"`
	TotalBytes int64  `json:"total_bytes"`
	upload.Progress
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
	w.mu.RUnlock()
	result := map[string]any{"enabled": enabled, "demo": w.demoMode, "paused": paused, "backfill": backfill}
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
		file.Close()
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
		} else {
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
	for _, part := range item.Parts {
		locked, ok := locks[filepath.ToSlash(filepath.Clean(part))]
		if !ok {
			continue
		}
		matched = true
		now, err := locked.file.Stat()
		if err != nil || uploadIdentity(now) != uploadIdentity(locked.info) {
			return matched, addedCount, errSourceChanged
		}
		status := "waiting_scan"
		mapping, _ := uploadMapping(cfg, locked.local)
		if mapping != nil && (mapping.AnalysisMode == "none" || (item.Status == "complete" && len(item.Missing) == 0)) {
			status = "queued"
		}
		j := db.UploadJob{
			ItemKey: item.Key, Title: item.Title, Library: item.Library, Status: status,
			Path: locked.local, Identity: uploadIdentity(now), Bytes: now.Size(),
			NextAt: now.ModTime().Add(time.Duration(cfg.MinAgeSeconds) * time.Second).Unix(),
		}
		added, err := w.db.AddUpload(w.rec.ID, j)
		if err != nil {
			w.db.AddEvent(w.rec.ID, "error", "upload", "Could not register upload for "+item.Title)
			return matched, addedCount, err
		} else if added {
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
			_ = w.db.UpdateUpload(w.rec.ID, j.ID, "failed", "Imported file is no longer on the local mount", 0)
			continue
		}
		if err != nil {
			for _, f := range locked {
				f.Close()
			}
			return nil, nil, err
		}
		if uploadIdentity(info) != j.Identity {
			file.Close()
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
				_ = w.db.SetUploadScanReady(w.rec.ID, job.ID)
			}
			w.NotifyUploads()
		}
		return
	}

	parts := make(map[string]bool, len(item.Parts))
	for _, part := range item.Parts {
		parts[normalizeArrPath(part, cfg.PathMappings)] = true
	}
	for i, job := range jobs {
		if i >= len(files) {
			_ = w.db.UpdateUpload(w.rec.ID, job.ID, "failed", "Analysis file verification is unavailable", 0)
			continue
		}
		info, err := files[i].Stat()
		if err == nil && parts[job.Path] && uploadIdentity(info) == job.Identity {
			if err := w.db.SetUploadScanReady(w.rec.ID, job.ID); err != nil {
				w.db.AddEvent(w.rec.ID, "error", "upload", "Could not mark verified analysis ready for transfer")
			}
		} else {
			_ = w.db.UpdateUpload(w.rec.ID, job.ID, "failed", "Scanned media no longer matches the imported file", 0)
		}
	}
}

func (w *ServerWorker) uploadLoop() {
	cfg := w.getCfgSnapshot().Uploads
	ctx := w.ctx
	_ = w.db.RecoverUploads(w.rec.ID)
	w.releaseImportOnlyUploads(cfg)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	accounts := make(map[string]time.Time)
	for _, mapping := range cfg.Mappings {
		for _, remote := range append(append([]string{}, mapping.Accounts...), mapping.Remote) {
			until, _ := strconv.ParseInt(w.db.GetAppSetting(w.accountCooldownKey(remote)), 10, 64)
			if until > time.Now().Unix() {
				accounts[remote] = time.Unix(until, 0)
			}
		}
	}
	nextScheduleCheck := time.Time{}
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
		now := time.Now()
		if len(cfg.Maintenance) > 0 && !now.Before(nextScheduleCheck) {
			w.scheduleUploadMaintenance(cfg, now)
			nextScheduleCheck = now.Add(time.Minute)
		}

		for ctx.Err() == nil {
			cfg = w.getCfgSnapshot().Uploads
			w.mu.RLock()
			paused := w.uploadPaused
			w.mu.RUnlock()
			outsideHours := cfg.Hours != nil && !inQuietHours(cfg.Hours.From, cfg.Hours.Until, time.Now().Hour())
			if paused || outsideHours || w.getCfgSnapshot().DryRun {
				break
			}
			j, err := w.db.AcquireUploadForSources(w.rec.ID, w.eligibleUploadSources(cfg, time.Now(), sourceChecks, draining))
			if err != nil {
				if !errors.Is(err, sql.ErrNoRows) {
					w.db.AddEvent(w.rec.ID, "error", "upload", "Could not read the upload queue")
				}
				break
			}
			w.runUpload(ctx, cfg, j, accounts)
		}
	}
}

func (w *ServerWorker) activeStreamLimits(cfg *config.UploadConfig) config.UploadRate {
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

type rateQuotaWait struct{ until time.Time }

func (e rateQuotaWait) Error() string { return "rclone account quota exhausted; waiting for cooldown" }

func (w *ServerWorker) accountCooldownKey(remote string) string {
	return "upload_account:" + w.rec.ID + ":" + remote
}

func (w *ServerWorker) runUpload(ctx context.Context, cfg *config.UploadConfig, j db.UploadJob, accounts map[string]time.Time) {
	w.mu.Lock()
	w.uploadActive = &activeUpload{ID: j.ID, Title: j.Title, Kind: j.Kind, TotalBytes: j.Bytes}
	w.mu.Unlock()
	w.bumpVersion(true)
	var err error
	if j.Kind == "upload" {
		err = w.sendUpload(ctx, cfg, j, accounts)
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
		if errors.Is(err, errAnalysisRequired) {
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
	} else {
		message := "Uploaded "
		if j.Kind != "upload" {
			message = "Completed maintenance job "
		}
		w.db.AddEvent(w.rec.ID, "info", "upload", message+j.Title)
	}
	if errors.Is(err, errSourceChanged) {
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

var errAnalysisRequired = errors.New("waiting for enabled media analysis before upload")

func (w *ServerWorker) sendUpload(ctx context.Context, cfg *config.UploadConfig, j db.UploadJob, accounts map[string]time.Time) error {
	mapping, relative := uploadMapping(cfg, j.Path)
	if mapping == nil {
		return errSourceChanged
	}
	if mapping.AnalysisMode != "none" {
		item, err := w.db.GetItem(w.rec.ID, j.ItemKey)
		if err != nil {
			return errors.New("could not verify media analysis readiness")
		}
		if item == nil {
			return fmt.Errorf("%w: media is no longer in the Plex catalog", errSourceChanged)
		}
		if item.Skipped || item.Status != "complete" || len(item.Missing) != 0 {
			if !item.Skipped {
				_, _ = w.db.EnqueueKeysBy(w.rec.ID, []string{j.ItemKey}, false, "system", "upload requires media analysis")
				w.wake()
			}
			return errAnalysisRequired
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
	group := fmt.Sprintf("sweeparr-%s-%d", w.rec.ID, j.ID)
	staged := group + ".part"
	stagePath := filepath.Join(cfg.StagingDir, staged)
	fdPath := fmt.Sprintf("/proc/self/fd/%d", file.Fd())
	if err := unix.Linkat(unix.AT_FDCWD, fdPath, unix.AT_FDCWD, stagePath, unix.AT_SYMLINK_FOLLOW); err != nil && !errors.Is(err, os.ErrExist) {
		return errors.New("cannot stage source file: staging must share its filesystem")
	}
	if stagedInfo, err := os.Lstat(stagePath); err != nil || !os.SameFile(info, stagedInfo) {
		return errors.New("staged file does not match the scan")
	}
	retainStage := false
	defer func() {
		if !retainStage {
			_ = os.Remove(stagePath)
		}
	}()
	// A status/progress failure must not leave the remote job reading an
	// unlinked source. Preserve staging if the remote stop cannot be confirmed;
	// the next attempt reconnects using the same stable rclone job group.
	finished := false
	defer func() {
		if !finished {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := client.StopGroup(stop, group); err != nil {
				retainStage = true
				w.db.AddEvent(w.rec.ID, "warning", "upload", "Remote transfer stop could not be confirmed; staged file retained for retry")
			}
		}
	}()
	job, err := client.Running(ctx, group)
	if err != nil {
		return err
	}

	rate := w.activeStreamLimits(cfg).UploadKiBps
	if mapping.Unthrottled {
		rate = 0
	}
	if len(cfg.StreamLimits) != 0 {
		if err := client.Rate(ctx, rate); err != nil {
			return err
		}
	}
	remotes := append(append([]string{}, mapping.Accounts...), mapping.Remote)
	var next time.Time
	for _, remote := range remotes {
		if job.ID == 0 {
			if until := accounts[remote]; time.Now().Before(until) {
				if next.IsZero() || until.Before(next) {
					next = until
				}
				continue
			}
			finished = false
			job, err = client.Start(ctx, cfg.StagingDir, staged, remote, path.Join(mapping.Destination, relative), group, mapping.RcloneOptions)
			if err != nil {
				return err
			}
		}
		status, err := w.waitUpload(ctx, client, job, group, j.ID, rate, !mapping.Unthrottled)
		if err != nil {
			return err
		}
		finished = status.Finished
		if status.Success {
			final, err := file.Stat()
			if err != nil || uploadIdentity(final) != j.Identity {
				return errSourceChanged
			}
			if mapping.VerifiedRemoteMount != "" {
				if err := removeVerifiedUpload(ctx, file, info, mapping, relative, cfg.StagingDir, group); err != nil {
					return err
				}
				cleanEmptyUploadDirectories(mapping.Source, relative, mapping.RemoveEmptyDirDepth)
				return nil
			}
			return nil
		}
		until := w.ruleCooldown(remote, status.Error, mapping.ErrorRules, time.Now())
		if until.IsZero() && status.QuotaExceeded() {
			minutes := cfg.QuotaCooldownMinutes
			if minutes == 0 {
				minutes = 1440
			}
			until = time.Now().Add(time.Duration(minutes) * time.Minute)
		}
		if until.IsZero() {
			return errors.New("rclone transfer failed; see the rclone service log")
		}
		accounts[remote] = until
		_ = w.db.SetAppSetting(w.accountCooldownKey(remote), strconv.FormatInt(until.Unix(), 10))
		if next.IsZero() || until.Before(next) {
			next = until
		}
		job = upload.Job{}
	}
	return rateQuotaWait{until: next}
}

func (w *ServerWorker) waitUpload(ctx context.Context, client *upload.Client, job upload.Job, group string, id, rate int64, throttled bool) (upload.JobStatus, error) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	lastProgress := time.Now()
	var lastBytes int64
	for {
		select {
		case <-ctx.Done():
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			client.StopGroup(stop, group)
			cancel()
			return upload.JobStatus{}, ctx.Err()
		case <-ticker.C:
		}
		status, err := client.Status(ctx, job)
		if err != nil || status.Finished {
			return status, err
		}
		if current := w.activeStreamLimits(w.getCfgSnapshot().Uploads).UploadKiBps; throttled && current != rate && client.Rate(ctx, current) == nil {
			rate = current
		}
		if p, err := client.Progress(ctx, group); err == nil {
			if p.Bytes > lastBytes {
				lastProgress = time.Now()
				lastBytes = p.Bytes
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
		timeout := w.getCfgSnapshot().Uploads.StallTimeoutSeconds
		if timeout > 0 && time.Since(lastProgress) > time.Duration(timeout)*time.Second {
			client.StopGroup(ctx, group)
			return upload.JobStatus{}, errors.New("rclone transfer stalled; retry scheduled")
		}
	}
}
