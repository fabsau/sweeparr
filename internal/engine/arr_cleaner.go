package engine

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/arr"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

const (
	maxForceImportTries    = 3
	removedDownloadTTLSecs = 7 * 24 * 3600
)

var (
	safeForceImportReasons = []string{
		"matched to series by id",
		"matched to movie by id",
		"unable to determine if file is a sample",
	}
	partialImportTitles = []string{
		"one or more episodes expected in this release were not imported or missing from the release",
		"one or more movies expected in this release were not imported or missing from the release",
	}
	fileMovingCommands = map[string]bool{
		"refreshmonitoreddownloads": true,
		"processmonitoreddownloads": true,
		"downloadedepisodesscan":    true,
		"downloadedmoviesscan":      true,
		"manualimport":              true,
		"checkforfinisheddownload":  true,
	}
)

func queueDownloadKey(rec arr.QueueRecord) string {
	if id := strings.TrimSpace(rec.DownloadID); id != "" {
		return id
	}
	return fmt.Sprintf("queue:%d", rec.ID)
}

func normalizedDownloadMapKey(instanceName, downloadID string) string {
	return strings.ToLower(strings.TrimSpace(instanceName)) + "|" + strings.ToLower(strings.TrimSpace(downloadID))
}

func matchesAnyPattern(text string, patterns []string) bool {
	if text == "" || len(patterns) == 0 {
		return false
	}
	low := strings.ToLower(text)
	for _, pat := range patterns {
		p := strings.ToLower(strings.TrimSpace(pat))
		if p != "" && strings.Contains(low, p) {
			return true
		}
	}
	return false
}

func matchesAnyText(texts []string, patterns []string) bool {
	if len(texts) == 0 || len(patterns) == 0 {
		return false
	}
	for _, t := range texts {
		if matchesAnyPattern(t, patterns) {
			return true
		}
	}
	return false
}

// queueRecordGroup collapses multi-record queue entries (such as Sonarr season packs
// where every episode shares the same downloadId) into a single strikeable unit.
type queueRecordGroup struct {
	DownloadKey    string
	Representative arr.QueueRecord
	Records        []arr.QueueRecord
	HasContentID   bool
}

// Resume at the next stable download ID, even if a failed deletion stays at
// the front of the Arr queue. Re-read the queue each pass, never replay a DELETE.
func resumeCleaner(groups []queueRecordGroup, next string) []queueRecordGroup {
	for i, g := range groups {
		if i > 0 && next != "" && strings.EqualFold(g.DownloadKey, next) {
			return append(append(make([]queueRecordGroup, 0, len(groups)), groups[i:]...), groups[:i]...)
		}
	}
	return groups
}

func groupQueueRecords(kind string, records []arr.QueueRecord) []queueRecordGroup {
	order := make([]string, 0, len(records))
	byKey := make(map[string]*queueRecordGroup, len(records))
	for _, rec := range records {
		rawKey := queueDownloadKey(rec)
		norm := strings.ToLower(rawKey)
		g, ok := byKey[norm]
		if !ok {
			order = append(order, norm)
			rep := rec
			rep.StatusMessages = append([]arr.QueueStatusMessage(nil), rec.StatusMessages...)
			g = &queueRecordGroup{
				DownloadKey:    rawKey,
				Representative: rep,
				Records:        []arr.QueueRecord{rec},
				HasContentID:   rec.HasContentID(kind),
			}
			byKey[norm] = g
			continue
		}
		g.Records = append(g.Records, rec)
		if rec.HasContentID(kind) {
			g.HasContentID = true
		}
		// Merge status messages & escalate representative state if any episode record in the pack is failing
		if len(rec.StatusMessages) > 0 {
			g.Representative.StatusMessages = append(g.Representative.StatusMessages, rec.StatusMessages...)
		}
		if strings.TrimSpace(g.Representative.ErrorMessage) == "" && strings.TrimSpace(rec.ErrorMessage) != "" {
			g.Representative.ErrorMessage = rec.ErrorMessage
		}
		if isFailedDownload(rec) || (!isFailedDownload(g.Representative) && !isImportIssue(g.Representative) && isImportIssue(rec)) {
			g.Representative.Status = rec.Status
			g.Representative.TrackedDownloadState = rec.TrackedDownloadState
			g.Representative.TrackedDownloadStatus = rec.TrackedDownloadStatus
		}
		if g.Representative.MovieID == 0 && rec.MovieID > 0 {
			g.Representative.MovieID = rec.MovieID
		}
		if g.Representative.SeriesID == 0 && rec.SeriesID > 0 {
			g.Representative.SeriesID = rec.SeriesID
		}
		if g.Representative.EpisodeID == 0 && rec.EpisodeID > 0 {
			g.Representative.EpisodeID = rec.EpisodeID
		}
	}
	out := make([]queueRecordGroup, 0, len(order))
	for _, norm := range order {
		out = append(out, *byKey[norm])
	}
	return out
}

func hasUnableToImportAutomatically(rec arr.QueueRecord) bool {
	for _, txt := range rec.AllStatusTexts() {
		if strings.HasPrefix(strings.ToLower(txt), "unable to import automatically") {
			return true
		}
	}
	return false
}

func isImportIssue(rec arr.QueueRecord) bool {
	state := strings.ToLower(strings.TrimSpace(rec.TrackedDownloadState))
	tstatus := strings.ToLower(strings.TrimSpace(rec.TrackedDownloadStatus))
	hasMessages := len(rec.AllStatusTexts()) > 0

	// Real-world Sonarr/Radarr edge case: state can remain "downloading" while
	// statusMessages already report "Unable to import automatically".
	if state == "downloading" && hasUnableToImportAutomatically(rec) {
		return true
	}

	switch state {
	case "importblocked", "importfailed", "failedpending":
		return hasMessages
	case "importpending":
		return hasMessages && (tstatus == "warning" || tstatus == "error")
	}
	if (tstatus == "warning" || tstatus == "error") && rec.SizeLeft <= 0 && hasMessages {
		return true
	}
	return false
}

var nonUpgradeReason = regexp.MustCompile(`^not (?:a custom format|a quality|an) upgrade for existing (episode|movie) file(?:s|\(s\))?(?:[.:]|$)`)

// A queue deletion affects the entire download. Inspect each original row,
// never just the merged representative or a filename containing a reason.
func rejectedNonUpgrade(kind string, records []arr.QueueRecord) bool {
	if len(records) == 0 {
		return false
	}
	target := "episode"
	switch kind {
	case "radarr":
		target = "movie"
	case "sonarr":
	default:
		return false
	}
	for _, r := range records {
		state := strings.ToLower(strings.TrimSpace(r.TrackedDownloadState))
		status := strings.ToLower(strings.TrimSpace(r.TrackedDownloadStatus))
		if r.ID <= 0 || strings.TrimSpace(r.DownloadID) == "" || !r.HasContentID(kind) ||
			!strings.EqualFold(r.Status, "completed") || r.SizeLeft != 0 ||
			(state != "importpending" && state != "importblocked" && state != "importfailed") ||
			(status != "warning" && status != "error") || strings.TrimSpace(r.ErrorMessage) != "" || len(r.StatusMessages) == 0 {
			return false
		}
		for _, sm := range r.StatusMessages {
			if len(sm.Messages) == 0 || isPartialImportTitle(sm.Title) {
				return false
			}
			for _, msg := range sm.Messages {
				reason := strings.ToLower(strings.TrimSpace(msg))
				match := nonUpgradeReason.FindStringSubmatch(reason)
				if len(match) != 2 || match[1] != target {
					return false
				}
			}
		}
	}
	return true
}

func isFailedDownload(rec arr.QueueRecord) bool {
	switch strings.ToLower(strings.TrimSpace(rec.TrackedDownloadState)) {
	case "downloadfailed", "failed":
		return true
	case "importblocked", "importfailed", "importpending", "importing", "imported", "failedpending":
		return false
	}
	switch strings.ToLower(strings.TrimSpace(rec.Status)) {
	case "failed", "error", "errored":
		return true
	}
	return false
}

func isStalledSignal(rec arr.QueueRecord) bool {
	st := strings.ToLower(strings.TrimSpace(rec.Status))
	msg := strings.ToLower(rec.CombinedStatusMessage())
	if st == "warning" || st == "failed" || st == "delay" {
		if strings.Contains(msg, "stalled") || strings.Contains(msg, "no connections") || strings.Contains(msg, "metadata") {
			return true
		}
	}
	return strings.Contains(msg, "download is stalled") || strings.Contains(msg, "stalled with no connections")
}

func isSafeForceImportReason(reason string) bool {
	low := strings.ToLower(strings.TrimSpace(reason))
	if low == "" {
		return false
	}
	for _, safe := range safeForceImportReasons {
		if strings.Contains(low, safe) {
			return true
		}
	}
	return false
}

func isSampleRejection(reason string) bool {
	return strings.EqualFold(strings.TrimSpace(reason), "sample")
}

func isPartialImportTitle(title string) bool {
	low := strings.ToLower(strings.TrimSpace(title))
	for _, partial := range partialImportTitles {
		if low == partial {
			return true
		}
	}
	return false
}

// isSafeForceImportCandidate checks Sweeparr's automatic import safety invariant:
// only attempt automatic ManualImport when tracked status is warning, state is
// importBlocked/importPending, and EVERY status message is a known-safe bookkeeping block.
func isSafeForceImportCandidate(rec arr.QueueRecord) bool {
	if !strings.EqualFold(strings.TrimSpace(rec.TrackedDownloadStatus), "warning") {
		return false
	}
	state := strings.ToLower(strings.TrimSpace(rec.TrackedDownloadState))
	if state != "importblocked" && state != "importpending" {
		return false
	}
	if len(rec.StatusMessages) == 0 {
		return false
	}
	anyReason := false
	for _, sm := range rec.StatusMessages {
		hasNonEmpty := false
		for _, m := range sm.Messages {
			if strings.TrimSpace(m) != "" {
				hasNonEmpty = true
				anyReason = true
				if !isSafeForceImportReason(m) && !isSampleRejection(m) {
					return false
				}
			}
		}
		if !hasNonEmpty && !isPartialImportTitle(sm.Title) && !isSafeForceImportReason(sm.Title) {
			return false
		}
	}
	return anyReason
}

type forceImportOutcome int

const (
	forceImportNotApplicable forceImportOutcome = iota
	forceImportDeferred
	forceImportTriggered
)

func (w *ServerWorker) trySafeForceImport(
	ctx context.Context,
	client *arr.Client,
	inst config.ArrInstance,
	rec arr.QueueRecord,
	dlKey string,
	actor string,
) forceImportOutcome {
	if !isSafeForceImportCandidate(rec) {
		return forceImportNotApplicable
	}
	tryKey := normalizedDownloadMapKey(inst.Name, dlKey)
	w.mu.RLock()
	tries := w.arrForceImportTries[tryKey]
	w.mu.RUnlock()
	if tries >= maxForceImportTries {
		return forceImportNotApplicable
	}

	// Never trigger ManualImport while Sonarr/Radarr is actively scanning/moving files.
	cmds, err := client.Commands(ctx)
	if err != nil {
		return forceImportDeferred
	}
	for _, cmd := range cmds {
		st := strings.ToLower(strings.TrimSpace(cmd.Status))
		if (st == "queued" || st == "started") && fileMovingCommands[strings.ToLower(strings.TrimSpace(cmd.Name))] {
			return forceImportDeferred
		}
	}

	candidates, err := client.ManualImportCandidates(ctx, dlKey)
	if err != nil {
		return forceImportDeferred
	}
	if len(candidates) == 0 {
		return forceImportNotApplicable
	}

	files := make([]arr.ManualImportFile, 0, len(candidates))
	for _, cand := range candidates {
		isSample := false
		for _, rej := range cand.Rejections {
			if isSampleRejection(rej.Reason) {
				isSample = true
				continue
			}
			if !isSafeForceImportReason(rej.Reason) {
				return forceImportNotApplicable
			}
		}
		if isSample {
			continue
		}
		f := arr.ManualImportFile{
			Path:         cand.Path,
			FolderName:   cand.FolderName,
			DownloadID:   cand.DownloadID,
			ReleaseGroup: cand.ReleaseGroup,
			IndexerFlags: cand.IndexerFlags,
			Quality:      cand.Quality,
			Languages:    cand.Languages,
		}
		if f.DownloadID == "" {
			f.DownloadID = dlKey
		}
		if inst.Kind == "radarr" {
			mid := cand.ResolvedMovieID()
			if mid <= 0 || (rec.MovieID > 0 && mid != rec.MovieID) {
				return forceImportNotApplicable
			}
			f.MovieID = mid
		} else {
			if cand.Series == nil || cand.Series.ID <= 0 || (rec.SeriesID > 0 && cand.Series.ID != rec.SeriesID) || len(cand.Episodes) == 0 {
				return forceImportNotApplicable
			}
			f.SeriesID = cand.Series.ID
			f.ReleaseType = cand.ReleaseType
			epIDs := make([]int64, 0, len(cand.Episodes))
			for _, ep := range cand.Episodes {
				if ep.ID > 0 {
					epIDs = append(epIDs, ep.ID)
				}
			}
			if len(epIDs) == 0 {
				return forceImportNotApplicable
			}
			f.EpisodeIDs = epIDs
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		return forceImportNotApplicable
	}

	// Count the attempt before returning so repeated failures eventually fall through to strikes.
	w.mu.Lock()
	if w.arrForceImportTries == nil {
		w.arrForceImportTries = map[string]int{}
	}
	w.arrForceImportTries[tryKey] = tries + 1
	w.mu.Unlock()

	if err := client.TriggerManualImport(ctx, files); err != nil {
		w.db.AddArrAction(db.ArrAction{
			ServerID: w.rec.ID, InstanceName: inst.Name, InstanceKind: inst.Kind,
			ActionType: "force_import", Title: strings.TrimSpace(rec.Title), Library: inst.Library,
			Status: "failed", Detail: fmt.Sprintf("Safe force import attempt %d/%d failed: %v", tries+1, maxForceImportTries, err),
			Actor: actor,
		})
		return forceImportDeferred
	}

	w.db.AddArrAction(db.ArrAction{
		ServerID: w.rec.ID, InstanceName: inst.Name, InstanceKind: inst.Kind,
		ActionType: "force_import", Title: strings.TrimSpace(rec.Title), Library: inst.Library,
		Status: "complete", Detail: fmt.Sprintf("Triggered safe ManualImport for %d file(s) via %s (attempt %d/%d)", len(files), inst.Name, tries+1, maxForceImportTries),
		Actor: actor,
	})
	w.db.AddEventUser(w.rec.ID, "info", "arr", actor, fmt.Sprintf("%s cleaner triggered safe force import for %s (%d file(s))", inst.Name, strings.TrimSpace(rec.Title), len(files)))
	return forceImportTriggered
}

func (w *ServerWorker) markDownloadRemoved(instanceName, downloadID string, now int64) {
	key := normalizedDownloadMapKey(instanceName, downloadID)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.arrRemovedDownloads == nil {
		w.arrRemovedDownloads = map[string]int64{}
	}
	// Prune stale entries to keep memory strictly bounded
	if len(w.arrRemovedDownloads) >= 2048 {
		cutoff := now - removedDownloadTTLSecs
		for k, ts := range w.arrRemovedDownloads {
			if ts < cutoff {
				delete(w.arrRemovedDownloads, k)
			}
		}
	}
	w.arrRemovedDownloads[key] = now
	delete(w.arrForceImportTries, key)
}

func (w *ServerWorker) wasDownloadRemovedBefore(instanceName, downloadID string, now int64) bool {
	key := normalizedDownloadMapKey(instanceName, downloadID)
	w.mu.RLock()
	ts, ok := w.arrRemovedDownloads[key]
	w.mu.RUnlock()
	return ok && now-ts <= removedDownloadTTLSecs
}

// evaluateQueueRecord applies strike-based evaluation to one grouped download
// and returns the updated strike state, whether a new strike was issued, and whether
// max strikes were reached (triggering removal via Sonarr/Radarr).
func evaluateQueueRecord(
	serverID string,
	inst config.ArrInstance,
	cleaner config.ArrCleanerConfig,
	rec arr.QueueRecord,
	prev *db.ArrQueueStrike,
	now int64,
) (updated db.ArrQueueStrike, struck bool, shouldRemove bool, strikeReason string) {
	dlKey := queueDownloadKey(rec)
	sizeBytes := max(int64(0), int64(rec.Size))
	sizeLeft := max(int64(0), int64(rec.SizeLeft))
	msg := rec.CombinedStatusMessage()
	etaSec := arr.ParseTimeLeft(rec.TimeLeft)
	patternMode := strings.ToLower(strings.TrimSpace(cleaner.ImportPatternMode))
	if patternMode != "include" {
		patternMode = "exclude"
	}

	updated = db.ArrQueueStrike{
		ServerID:          serverID,
		InstanceName:      inst.Name,
		InstanceKind:      inst.Kind,
		QueueID:           rec.ID,
		DownloadID:        dlKey,
		Title:             strings.TrimSpace(rec.Title),
		Protocol:          strings.ToLower(strings.TrimSpace(rec.Protocol)),
		DownloadClient:    strings.TrimSpace(rec.DownloadClient),
		TrackedStatus:     strings.ToLower(strings.TrimSpace(rec.TrackedDownloadStatus)),
		TrackedState:      strings.TrimSpace(rec.TrackedDownloadState),
		StatusMessage:     msg,
		SizeBytes:         sizeBytes,
		SizeLeftBytes:     sizeLeft,
		LastSizeLeftBytes: sizeLeft,
		ETASeconds:        etaSec,
		FirstSeenAt:       now,
		LastCheckedAt:     now,
		LastProgressAt:    now,
	}
	if prev != nil {
		updated.FirstSeenAt = prev.FirstSeenAt
		updated.LastSizeLeftBytes = prev.SizeLeftBytes
		updated.StalledStrikes = prev.StalledStrikes
		updated.SlowStrikes = prev.SlowStrikes
		updated.ImportStrikes = prev.ImportStrikes
		updated.LastStrikeReason = prev.LastStrikeReason
		updated.LastStrikeKind = prev.LastStrikeKind
		updated.LastProgressAt = prev.LastProgressAt
	}

	// In "exclude" mode (default), matching ignore patterns suppresses all strikes.
	if patternMode == "exclude" && matchesAnyPattern(msg+" "+updated.Title, cleaner.IgnorePatterns) {
		updated.Ignored = true
		return updated, false, false, ""
	}

	// Calculate observed transfer speed since previous check
	var dt int64
	var delta int64
	if prev != nil && prev.LastCheckedAt > 0 && now > prev.LastCheckedAt {
		dt = now - prev.LastCheckedAt
		delta = prev.SizeLeftBytes - sizeLeft
		if delta > 0 {
			updated.SpeedBps = delta / dt
			updated.LastProgressAt = now
			if updated.ETASeconds == 0 && sizeLeft > 0 && updated.SpeedBps > 0 {
				updated.ETASeconds = sizeLeft / updated.SpeedBps
			}
		}
	}

	// The download client has already declared a terminal failure. A lack
	// of progress or a warning alone still needs the configured strike policy.
	if isFailedDownload(rec) {
		if msg == "" {
			msg = "Download client reported a failed download"
		}
		updated.LastStrikeKind = "download_failed"
		updated.LastStrikeReason = msg
		return updated, true, true, msg
	}

	// 1. Failed / Blocked Import evaluation
	if cleaner.ImportFailedEnabled && isImportIssue(rec) {
		if patternMode == "include" {
			// Include mode: ONLY strike failed imports matching at least one configured pattern
			if len(cleaner.IgnorePatterns) == 0 || !matchesAnyText(rec.AllStatusTexts(), cleaner.IgnorePatterns) {
				return updated, false, false, ""
			}
		}
		updated.ImportStrikes++
		reason := msg
		if reason == "" {
			reason = fmt.Sprintf("Import %s (%s)", updated.TrackedState, updated.TrackedStatus)
		}
		updated.LastStrikeKind = "import_failed"
		updated.LastStrikeReason = reason
		struck = true
		strikeReason = fmt.Sprintf("Import strike %d/%d: %s", updated.ImportStrikes, cleaner.ImportFailedMaxStrikes, reason)
		if updated.ImportStrikes >= cleaner.ImportFailedMaxStrikes {
			shouldRemove = true
		}
		return updated, struck, shouldRemove, strikeReason
	}

	// Arr reports SABnzbd's Checking queue as downloading, even when only
	// one other job is transferring. Require evidence of an active Usenet
	// transfer before inferring stalls. Explicit failures are handled above.
	if updated.Protocol == "usenet" && !isStalledSignal(rec) &&
		(!strings.EqualFold(rec.Status, "downloading") || sizeLeft >= sizeBytes || etaSec <= 0) {
		updated.StalledStrikes, updated.SlowStrikes = 0, 0
		if updated.LastStrikeKind == "stalled" || updated.LastStrikeKind == "slow" {
			updated.LastStrikeKind, updated.LastStrikeReason = "", ""
		}
		return updated, false, false, ""
	}

	// Queueing and pausing can legitimately leave the byte count unchanged.
	// An explicit stalled signal can apply before a client reports active transfer.
	isDownloading := sizeLeft > 0 && (strings.EqualFold(rec.Status, "downloading") ||
		strings.EqualFold(rec.Status, "warning") || isStalledSignal(rec))

	if isDownloading {
		stalled := false
		if cleaner.StalledEnabled {
			if isStalledSignal(rec) {
				stalled = true
			} else if prev != nil && dt > 0 && delta <= cleaner.StalledMinProgressDeltaBytes {
				stalled = true
			}
		}
		if stalled {
			updated.StalledStrikes++
			reason := "No download progress since last check"
			if msg != "" {
				reason = msg
			}
			updated.LastStrikeKind = "stalled"
			updated.LastStrikeReason = reason
			struck = true
			strikeReason = fmt.Sprintf("Stalled strike %d/%d: %s", updated.StalledStrikes, cleaner.StalledMaxStrikes, reason)
			if updated.StalledStrikes >= cleaner.StalledMaxStrikes {
				shouldRemove = true
			}
			return updated, struck, shouldRemove, strikeReason
		}

		// Progress was made -> reset stalled strikes if configured, then check slow speed / excessive ETA
		if delta > cleaner.StalledMinProgressDeltaBytes && cleaner.ResetStrikesOnProgress {
			updated.StalledStrikes = 0
		}

		if cleaner.SlowEnabled && prev != nil && dt > 0 {
			minBps := cleaner.SlowMinSpeedKiBps * 1024
			maxETASec := int64(cleaner.SlowMaxETAMinutes) * 60
			slowSpeed := minBps > 0 && updated.SpeedBps < minBps
			slowETA := maxETASec > 0 && updated.ETASeconds > maxETASec
			if slowSpeed || slowETA {
				updated.SlowStrikes++
				var reason string
				if slowSpeed {
					reason = fmt.Sprintf("Download speed %d KiB/s below minimum %d KiB/s", updated.SpeedBps/1024, cleaner.SlowMinSpeedKiBps)
				} else {
					reason = fmt.Sprintf("Estimated time %dm exceeds maximum %dm", updated.ETASeconds/60, cleaner.SlowMaxETAMinutes)
				}
				updated.LastStrikeKind = "slow"
				updated.LastStrikeReason = reason
				struck = true
				strikeReason = fmt.Sprintf("Slow strike %d/%d: %s", updated.SlowStrikes, cleaner.SlowMaxStrikes, reason)
				if updated.SlowStrikes >= cleaner.SlowMaxStrikes {
					shouldRemove = true
				}
				return updated, struck, shouldRemove, strikeReason
			}
			if cleaner.ResetStrikesOnProgress && delta > 0 {
				updated.SlowStrikes = 0
			}
		}
	}

	return updated, false, false, ""
}

// RunArrCleanerNow runs one queue cleaner pass across all enabled Sonarr/Radarr instances.
func (w *ServerWorker) RunArrCleanerNow(ctx context.Context, actor string) (checked int, struck int, removed int, err error) {
	return w.runArrCleaner(ctx, actor, 40*time.Second)
}

func (w *ServerWorker) runArrCleaner(ctx context.Context, actor string, removalTimeout time.Duration) (checked int, struck int, removed int, err error) {
	if actor == "" {
		actor = "system"
	}
	w.mu.RLock()
	cfg := cloneArrConfig(w.cfg.Arr)
	serverDryRun := w.cfg.DryRun
	demo := w.demoMode
	w.mu.RUnlock()

	if !cfg.Enabled {
		return 0, 0, 0, fmt.Errorf("Arr automation is disabled")
	}

	w.mu.Lock()
	if w.arrCleaning {
		w.mu.Unlock()
		return 0, 0, 0, fmt.Errorf("queue cleaner is already running")
	}
	w.arrCleaning = true
	w.mu.Unlock()
	w.bumpVersion(false)
	defer func() {
		w.mu.Lock()
		w.arrCleaning = false
		w.arrLastCleanerAt = time.Now().Unix()
		w.mu.Unlock()
		if ctx.Err() == context.DeadlineExceeded {
			w.db.AddEventUser(w.rec.ID, "warning", "arr", actor, fmt.Sprintf("Cleaner deadline reached after %d checks and %d removals. Remaining work deferred.", checked, removed))
		}
		w.bumpVersion(true)
	}()

	if demo {
		return w.simulateArrCleanerPass(cfg, serverDryRun, actor)
	}

	dryRun := cfg.Cleaner.DryRun || serverDryRun
	now := time.Now().Unix()
	for _, inst := range cfg.Instances {
		if err := ctx.Err(); err != nil {
			return checked, struck, removed, err
		}
		remaining := cfg.Cleaner.MaxRemovals
		if remaining < 1 || remaining > 100 {
			remaining = 20
		}
		if !inst.Enabled {
			continue
		}
		client, cErr := w.arrClientFor(inst)
		if cErr != nil {
			w.recordArrInstanceError(inst, cErr)
			continue
		}
		records, qErr := client.Queue(ctx)
		if qErr != nil {
			w.recordArrInstanceError(inst, qErr)
			continue
		}

		// Group records by downloadId FIRST so season packs with N episodes
		// are evaluated and struck ONCE per download instead of N times.
		cursor := "cleaner_next:" + w.rec.ID + ":" + strings.ToLower(inst.Name)
		groups := resumeCleaner(groupQueueRecords(inst.Kind, records), w.db.GetAppSetting(cursor))
		activeDownloadIDs := make([]string, 0, len(groups))
		activeExternalIDs := make([]int64, 0, len(records))
		seenExt := make(map[int64]bool, len(records))

		for _, rec := range records {
			if !isActiveQueueStateForHunt(strings.ToLower(strings.TrimSpace(rec.TrackedDownloadState))) {
				continue
			}
			if inst.Kind == "radarr" && rec.MovieID > 0 && !seenExt[rec.MovieID] {
				seenExt[rec.MovieID] = true
				activeExternalIDs = append(activeExternalIDs, rec.MovieID)
			} else if inst.Kind == "sonarr" && rec.EpisodeID > 0 && !seenExt[rec.EpisodeID] {
				seenExt[rec.EpisodeID] = true
				activeExternalIDs = append(activeExternalIDs, rec.EpisodeID)
			}
		}

		for groupIndex, group := range groups {
			if err := ctx.Err(); err != nil {
				return checked, struck, removed, err
			}
			rec := group.Representative
			dlKey := group.DownloadKey
			activeDownloadIDs = append(activeDownloadIDs, dlKey)

			// A terminal failure can be purged without a title match. Ambiguous
			// imports and progress-based rules still honor the unmatched policy.
			if !group.HasContentID && !cfg.Cleaner.ProcessNoContentID && !isFailedDownload(rec) {
				continue
			}

			checked++

			// Before striking a blocked import, try safe ManualImport for bookkeeping blocks
			if cfg.Cleaner.AutoForceImport && !dryRun && group.HasContentID && !isFailedDownload(rec) && isImportIssue(rec) {
				outcome := w.trySafeForceImport(ctx, client, inst, rec, dlKey, actor)
				if outcome != forceImportNotApplicable {
					// Deferred or triggered — do not strike while Sonarr/Radarr processes it
					continue
				}
			}

			prev, _ := w.db.GetArrQueueStrike(w.rec.ID, inst.Name, dlKey)
			updated, gotStrike, shouldRemove, reason := evaluateQueueRecord(w.rec.ID, inst, cfg.Cleaner, rec, prev, now)
			if gotStrike {
				struck++
			}
			// Only shorten an eligible import strike after the configured
			// enable, pattern, content and force-import checks have passed.
			nonUpgrade := gotStrike && updated.LastStrikeKind == "import_failed" && rejectedNonUpgrade(inst.Kind, group.Records)
			if nonUpgrade {
				shouldRemove = true
				reason = "Rejected non-upgrade: " + updated.LastStrikeReason
			}
			if shouldRemove {
				isRecurring := w.wasDownloadRemovedBefore(inst.Name, dlKey, now)
				// Never trigger redownload for unmatched downloads or recurring bad hashes
				skipRedownload := !cfg.Cleaner.TriggerRedownload || !group.HasContentID || isRecurring || nonUpgrade
				useChangeCategory := cfg.Cleaner.ChangeCategory && strings.EqualFold(updated.Protocol, "torrent")
				useRemoveFromClient := cfg.Cleaner.RemoveFromClient && !useChangeCategory
				blocklist := cfg.Cleaner.BlocklistRelease && group.HasContentID

				if dryRun {
					_ = w.db.UpsertArrQueueStrike(updated)
					w.db.AddArrAction(db.ArrAction{
						ServerID:     w.rec.ID,
						InstanceName: inst.Name,
						InstanceKind: inst.Kind,
						ActionType:   "cleanup_remove",
						Title:        updated.Title,
						Library:      inst.Library,
						Status:       "dry_run",
						Detail:       fmt.Sprintf("[Dry-run] Would remove (redownload=%v): %s", !skipRedownload, reason),
						Actor:        actor,
					})
					w.db.AddEventUser(w.rec.ID, "info", "arr", actor, fmt.Sprintf("[Dry-run] %s cleaner would remove %s (%s)", inst.Name, updated.Title, reason))
				} else {
					// Do not consume a strike or issue a removal after this pass expires.
					if err := ctx.Err(); err != nil {
						return checked, struck, removed, err
					}
					if remaining == 0 {
						_ = w.db.UpsertArrQueueStrike(updated)
						continue
					}
					remaining--
					if err := w.db.SetAppSetting(cursor, groups[(groupIndex+1)%len(groups)].DownloadKey); err != nil {
						return checked, struck, removed, fmt.Errorf("save cleaner progress: %w", err)
					}
					request, cancel := context.WithTimeout(ctx, removalTimeout)
					delErr := client.DeleteQueueItem(request, rec.ID, useRemoveFromClient, blocklist, skipRedownload, useChangeCategory)
					timedOut := request.Err() != nil
					cancel()
					if delErr != nil && timedOut {
						_ = w.db.UpsertArrQueueStrike(updated)
						if ctx.Err() != nil {
							return checked, struck, removed, ctx.Err()
						}
						// Arr can finish a DELETE after our response deadline.
						// Keep counting strikes but never retry from this snapshot.
						remaining = 0
						err = delErr
						w.db.AddEventUser(w.rec.ID, "warning", "arr", actor, inst.Name+" cleanup timed out. Remaining removals deferred until the next queue check.")
						continue
					}
					if delErr != nil {
						_ = w.db.UpsertArrQueueStrike(updated)
						w.db.AddArrAction(db.ArrAction{
							ServerID:     w.rec.ID,
							InstanceName: inst.Name,
							InstanceKind: inst.Kind,
							ActionType:   "cleanup_remove",
							Title:        updated.Title,
							Library:      inst.Library,
							Status:       "failed",
							Detail:       fmt.Sprintf("Removal failed (%s): %v", reason, delErr),
							Actor:        actor,
						})
						w.db.AddEventUser(w.rec.ID, "error", "arr", actor, fmt.Sprintf("%s cleaner failed to remove %s: %v", inst.Name, updated.Title, delErr))
					} else {
						removed++
						w.markDownloadRemoved(inst.Name, dlKey, now)
						_ = w.db.DeleteArrQueueStrike(w.rec.ID, inst.Name, dlKey)
						redlNote := fmt.Sprintf("redownload=%v", !skipRedownload)
						if isRecurring {
							redlNote = "redownload=false (recurring download loop guard)"
						} else if !group.HasContentID {
							redlNote = "redownload=false (no content ID)"
						}
						detail := fmt.Sprintf("Removed via %s (client=%v, changeCategory=%v, blocklist=%v, %s): %s",
							inst.Name, useRemoveFromClient, useChangeCategory, blocklist, redlNote, reason)
						w.db.AddArrAction(db.ArrAction{
							ServerID:     w.rec.ID,
							InstanceName: inst.Name,
							InstanceKind: inst.Kind,
							ActionType:   "cleanup_remove",
							Title:        updated.Title,
							Library:      inst.Library,
							Status:       "complete",
							Detail:       detail,
							Actor:        actor,
						})
						w.db.AddEventUser(w.rec.ID, "warning", "arr", actor, fmt.Sprintf("%s cleaner removed %s — %s", inst.Name, updated.Title, reason))
					}
				}
			} else {
				_ = w.db.UpsertArrQueueStrike(updated)
				if gotStrike {
					w.db.AddArrAction(db.ArrAction{
						ServerID:     w.rec.ID,
						InstanceName: inst.Name,
						InstanceKind: inst.Kind,
						ActionType:   "strike",
						Title:        updated.Title,
						Library:      inst.Library,
						Status:       "warning",
						Detail:       reason,
						Actor:        actor,
					})
					// Individual strikes are already retained in Arr activity.
				}
			}
		}
		_ = w.db.PruneArrQueueStrikes(w.rec.ID, inst.Name, activeDownloadIDs)
		_ = w.db.SetArrQueueMembership(w.rec.ID, inst.Name, activeExternalIDs)
	}
	return checked, struck, removed, err
}

// RemoveArrQueueItem manually removes a tracked stuck download via Sonarr/Radarr API.
func (w *ServerWorker) RemoveArrQueueItem(ctx context.Context, instanceName, downloadID string, removeFromClient, blocklist, triggerRedownload, changeCategory *bool, actor string) error {
	if actor == "" {
		actor = "system"
	}
	strike, err := w.db.GetArrQueueStrike(w.rec.ID, instanceName, downloadID)
	if err != nil {
		return err
	}
	if strike == nil {
		return fmt.Errorf("queue item not found")
	}
	w.mu.RLock()
	cfg := cloneArrConfig(w.cfg.Arr)
	demo := w.demoMode
	w.mu.RUnlock()

	useChangeCat := cfg.Cleaner.ChangeCategory && strings.EqualFold(strike.Protocol, "torrent")
	if changeCategory != nil {
		useChangeCat = *changeCategory && strings.EqualFold(strike.Protocol, "torrent")
	}
	rmClient := cfg.Cleaner.RemoveFromClient
	if removeFromClient != nil {
		rmClient = *removeFromClient
	}
	if useChangeCat {
		rmClient = false
	}
	bl := cfg.Cleaner.BlocklistRelease
	if blocklist != nil {
		bl = *blocklist
	}
	redl := cfg.Cleaner.TriggerRedownload
	if triggerRedownload != nil {
		redl = *triggerRedownload
	}

	if demo {
		_ = w.db.DeleteArrQueueStrike(w.rec.ID, instanceName, downloadID)
		w.db.AddArrAction(db.ArrAction{
			ServerID:     w.rec.ID,
			InstanceName: instanceName,
			InstanceKind: strike.InstanceKind,
			ActionType:   "manual_remove",
			Title:        strike.Title,
			Status:       "complete",
			Detail:       fmt.Sprintf("Removed via %s (client=%v, changeCategory=%v, blocklist=%v, redownload=%v)", instanceName, rmClient, useChangeCat, bl, redl),
			Actor:        actor,
		})
		w.db.AddEventUser(w.rec.ID, "info", "arr", actor, fmt.Sprintf("Removed stuck download %s via %s", strike.Title, instanceName))
		w.bumpVersion(true)
		return nil
	}

	var target *config.ArrInstance
	for i := range cfg.Instances {
		if strings.EqualFold(cfg.Instances[i].Name, instanceName) {
			target = &cfg.Instances[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("Arr instance %q not found", instanceName)
	}
	client, err := w.arrClientFor(*target)
	if err != nil {
		return err
	}
	if err := client.DeleteQueueItem(ctx, strike.QueueID, rmClient, bl, !redl, useChangeCat); err != nil {
		return err
	}
	w.markDownloadRemoved(instanceName, downloadID, time.Now().Unix())
	_ = w.db.DeleteArrQueueStrike(w.rec.ID, instanceName, downloadID)
	w.db.AddArrAction(db.ArrAction{
		ServerID:     w.rec.ID,
		InstanceName: instanceName,
		InstanceKind: target.Kind,
		ActionType:   "manual_remove",
		Title:        strike.Title,
		Library:      target.Library,
		Status:       "complete",
		Detail:       fmt.Sprintf("Removed via %s (client=%v, changeCategory=%v, blocklist=%v, redownload=%v)", instanceName, rmClient, useChangeCat, bl, redl),
		Actor:        actor,
	})
	w.db.AddEventUser(w.rec.ID, "info", "arr", actor, fmt.Sprintf("Removed %s via %s (redownload=%v)", strike.Title, instanceName, redl))
	w.bumpVersion(true)
	return nil
}
