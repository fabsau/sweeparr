package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

type reservationDiag struct {
	ObservedActivities []string
	TelemetryErrors    int
	LastTelemetryErr   string
}

func (w *ServerWorker) now() time.Time {
	if w.nowFn != nil {
		return w.nowFn()
	}
	return time.Now()
}

func (w *ServerWorker) recordReservationDiag(opID string, acts []media.ActivityInfo, actErr error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.resDiag == nil {
		w.resDiag = map[string]*reservationDiag{}
	}
	d := w.resDiag[opID]
	if d == nil {
		d = &reservationDiag{}
		w.resDiag[opID] = d
	}
	if actErr != nil {
		d.TelemetryErrors++
		d.LastTelemetryErr = config.SanitizeText(actErr.Error(), 200)
		return
	}
	for _, a := range acts {
		if len(d.ObservedActivities) >= 5 {
			break
		}
		entry := strings.TrimSpace(a.Type) + "|" + strings.TrimSpace(a.Subtitle)
		if entry != "|" && !slices.Contains(d.ObservedActivities, entry) {
			d.ObservedActivities = append(d.ObservedActivities, entry)
		}
	}
}

func (w *ServerWorker) takeReservationDiag(opID string) reservationDiag {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.resDiag == nil {
		return reservationDiag{}
	}
	d := w.resDiag[opID]
	delete(w.resDiag, opID)
	if d == nil {
		return reservationDiag{}
	}
	return *d
}

func capabilitySupportsNoMatch(capName string) bool {
	switch capName {
	case "intro", "credits", "ads":
		return true
	default:
		return false
	}
}

func newOperationID(capability, ratingKey string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s-%s", capability, ratingKey, hex.EncodeToString(b[:]))
}

func isHeavyPlexActivity(a media.ActivityInfo) bool {
	t := strings.ToLower(strings.TrimSpace(a.Type))
	if strings.HasPrefix(t, "media.generate.") ||
		strings.Contains(t, "analy") ||
		strings.Contains(t, "loudness") ||
		strings.Contains(t, "marker") ||
		strings.Contains(t, "bif") ||
		strings.Contains(t, "index") {
		return true
	}
	return false
}

// checkFreshActivity queries live Plex activities before any heavy dispatch and
// records success or error instead of silently discarding failures.
func (w *ServerWorker) checkFreshActivity(ctx context.Context) ([]media.ActivityInfo, error) {
	actCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	acts, err := w.adapter.Activities(actCtx)
	cancel()
	w.mu.Lock()
	w.activitiesCheckedAt = time.Now().Unix()
	if err != nil {
		w.activitiesKnown = false
		w.activitiesErr = err.Error()
		w.activities = nil
	} else {
		w.activitiesKnown = true
		w.activitiesErr = ""
		w.activities = acts
	}
	w.mu.Unlock()
	return acts, err
}

func firstHeavyActivity(acts []media.ActivityInfo) (media.ActivityInfo, bool) {
	for _, a := range acts {
		if isHeavyPlexActivity(a) {
			return a, true
		}
	}
	return media.ActivityInfo{}, false
}

func activityMatchLabel(item *db.MediaItem) string {
	if item == nil {
		return ""
	}
	if item.Kind == "episode" && item.GrandparentTitle != "" {
		return fmt.Sprintf("%s S%02d E%02d", item.GrandparentTitle, item.ParentIndex, item.ItemIndex)
	}
	if item.Kind == "movie" && item.Year > 0 {
		return fmt.Sprintf("%s (%d)", item.Title, item.Year)
	}
	return item.Title
}

func activityMatchesCapability(a media.ActivityInfo, capability string) bool {
	kind := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(a.Type)), "media.generate.")
	switch capability {
	case "intro":
		return strings.Contains(kind, "intro") || strings.Contains(kind, "marker")
	case "credits":
		return strings.Contains(kind, "credit") || strings.Contains(kind, "marker")
	case "previews":
		return strings.Contains(kind, "bif") || strings.Contains(kind, "preview") || strings.Contains(kind, "index")
	case "deep_analysis":
		return strings.Contains(kind, "analy")
	case "loudness":
		return strings.Contains(kind, "loudness")
	case "voice":
		return strings.Contains(kind, "voice")
	case "chapters":
		return strings.Contains(kind, "chapter")
	case "ads":
		return strings.Contains(kind, "ad") || strings.Contains(kind, "commercial")
	default:
		return capability != "" && strings.HasPrefix(kind, capability)
	}
}

// parseCompleteNumber parses a leading sequence of ASCII digits and returns
// (value, remainingString, ok).
func parseCompleteNumber(s string) (int, string, bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, s, false
	}
	n, err := strconv.Atoi(s[:i])
	if err != nil {
		return 0, s, false
	}
	return n, s[i:], true
}

// validSeasonSuffix allows only end-of-string or a complete episode token
// (e.g. " E02", "E02", " E02 - Title", " E02 — Title") after the season number.
func validSeasonSuffix(rest string) bool {
	if rest == "" {
		return true
	}
	trimmed := strings.TrimLeft(rest, " \t")
	if len(trimmed) < 2 || (trimmed[0] != 'e' && trimmed[0] != 'E') {
		return false
	}
	_, afterEp, ok := parseCompleteNumber(trimmed[1:])
	if !ok {
		return false
	}
	if afterEp == "" {
		return true
	}
	afterEp = strings.TrimLeft(afterEp, " \t")
	return strings.HasPrefix(afterEp, "-") || strings.HasPrefix(afterEp, "—")
}

func subtitleMatchesSeason(sub, show string, seasonNum int, parentTitle string) bool {
	sub = strings.TrimSpace(sub)
	show = strings.TrimSpace(show)
	if sub == "" || show == "" {
		return false
	}
	subLower := strings.ToLower(sub)
	showLower := strings.ToLower(show)
	if !strings.HasPrefix(subLower, showLower) {
		return false
	}
	rem := sub[len(show):]
	if rem == "" {
		return false
	}
	// Require a separator after the show title so "Example" does not match "Example2".
	first := rem[0]
	if first != ' ' && first != '\t' && first != '-' && !strings.HasPrefix(rem, "—") {
		return false
	}
	rem = strings.TrimSpace(strings.TrimLeft(strings.TrimPrefix(strings.TrimSpace(rem), "—"), "-"))
	if rem == "" {
		return false
	}
	// Exact match against Plex's localized parentTitle (e.g. "Specials", "Staffel 10", "Season 10").
	if pt := strings.TrimSpace(parentTitle); pt != "" && strings.EqualFold(rem, pt) {
		return true
	}
	// Specials (season 0) may appear as "Specials" even when parentTitle is unset.
	if seasonNum == 0 && strings.EqualFold(rem, "Specials") {
		return true
	}
	// "S<digits>" form with complete numeric token and recognized suffix only.
	if rem[0] == 's' || rem[0] == 'S' {
		if n, afterNum, ok := parseCompleteNumber(rem[1:]); ok {
			return n == seasonNum && validSeasonSuffix(afterNum)
		}
	}
	// "<LocalizedSeasonWord> <digits>" form (e.g. Season/Staffel/Saison/Temporada/Stagione 10).
	for _, word := range []string{"season", "staffel", "saison", "temporada", "stagione"} {
		if len(rem) > len(word) && strings.EqualFold(rem[:len(word)], word) && (rem[len(word)] == ' ' || rem[len(word)] == '\t') {
			afterWord := strings.TrimLeft(rem[len(word):], " \t")
			if n, afterNum, ok := parseCompleteNumber(afterWord); ok && strings.TrimSpace(afterNum) == "" {
				return n == seasonNum
			}
		}
	}
	return false
}

func activityMatchesSubject(a media.ActivityInfo, res *db.AnalysisReservation, item *db.MediaItem) bool {
	sub := strings.TrimSpace(a.Subtitle)
	if sub == "" || item == nil {
		return false
	}
	if label := activityMatchLabel(item); label != "" && strings.EqualFold(sub, label) {
		return true
	}
	// For movies with a known year, Plex may report either "Title (Year)" or bare "Title"
	// (never a different year or sequel).
	if item.Kind == "movie" && item.Year > 0 && strings.EqualFold(sub, item.Title) {
		return true
	}
	if res != nil && (res.SubjectKind == "season" || (res.Capability == "intro" && res.SeasonKey != "")) {
		return subtitleMatchesSeason(sub, item.GrandparentTitle, item.ParentIndex, item.ParentTitle)
	}
	return false
}

// reservationFileUnchanged verifies that the local file recorded on the
// reservation still exists as a regular file with the exact same identity
// (size, mtime, inode) before any positive Plex result is credited.
func reservationFileUnchanged(res *db.AnalysisReservation) (bool, string) {
	if res == nil || res.FilePath == "" || res.FileIdentity == "" {
		return true, ""
	}
	info, err := os.Stat(res.FilePath)
	if err != nil {
		return false, "local file missing or unreadable during " + res.Capability + " analysis"
	}
	if !info.Mode().IsRegular() {
		return false, "local file is no longer a regular file during " + res.Capability + " analysis"
	}
	if uploadIdentity(info) != res.FileIdentity {
		return false, "local file identity changed during " + res.Capability + " analysis"
	}
	return true, ""
}

// activityMatchesReservation requires BOTH a compatible operation type and a
// matching item/season subject so unrelated heavy Plex work (which still blocks
// dispatch via firstHeavyActivity) is never attributed as evidence for this slot.
func activityMatchesReservation(a media.ActivityInfo, res *db.AnalysisReservation, item *db.MediaItem) bool {
	if !isHeavyPlexActivity(a) || res == nil {
		return false
	}
	return activityMatchesCapability(a, res.Capability) && activityMatchesSubject(a, res, item)
}

// sampleSubmittedReservation performs one immediate Plex /activities sample right
// after request acceptance so fast-finishing jobs are captured at t=0 without
// spawning a parallel poller. Caller holds w.coordMu.
func (w *ServerWorker) sampleSubmittedReservation(ctx context.Context, res *db.AnalysisReservation, item *db.MediaItem) {
	if res == nil || res.Provider != "plex" || res.Lifecycle != "submitted" {
		return
	}
	acts, actErr := w.checkFreshActivity(ctx)
	w.recordReservationDiag(res.OperationID, acts, actErr)
	if actErr != nil {
		return
	}
	for _, a := range acts {
		if activityMatchesReservation(a, res, item) {
			now := w.now().Unix()
			res.Lifecycle = "running"
			if res.StartedAt == 0 {
				res.StartedAt = now
			}
			res.LastSeenAt = now
			detail := strings.TrimSpace(a.Title)
			if a.Subtitle != "" {
				detail = strings.TrimSpace(detail + " — " + a.Subtitle)
			}
			if detail != "" {
				res.Detail = detail
			}
			_ = w.db.UpdateAnalysisReservation(*res)
			w.bumpVersion(false)
			return
		}
	}
}

func sameFileParts(a, b []db.MediaFilePart) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Key != b[i].Key || a[i].Path != b[i].Path || a[i].Size != b[i].Size {
			return false
		}
	}
	return true
}

// preserveUncheckedChapters retains previously verified chapter state on an
// unchanged file when an inspection intentionally skipped chapter image GETs
// (VerifyChapters=false). Changed parts or previously missing chapters are
// never preserved, and evidence is never transferred between siblings.
func preserveUncheckedChapters(prev, updated *db.MediaItem) {
	if prev == nil || updated == nil || !sameFileParts(prev.FileParts, updated.FileParts) {
		return
	}
	if !slices.Contains(prev.Missing, "chapters") {
		updated.Missing = slices.DeleteFunc(slices.Clone(updated.Missing), func(s string) bool { return s == "chapters" })
		if len(updated.Missing) == 0 {
			updated.Status = "complete"
		}
	}
	if len(updated.VersionMissing) > 0 && len(prev.VersionMissing) > 0 {
		for partKey, miss := range updated.VersionMissing {
			if prevMiss, ok := prev.VersionMissing[partKey]; ok && !slices.Contains(prevMiss, "chapters") {
				updated.VersionMissing[partKey] = slices.DeleteFunc(slices.Clone(miss), func(s string) bool { return s == "chapters" })
			}
		}
	}
}

// mergeSingleCapabilityState updates only capName on an unchanged item so
// partial single-capability reconciliations (e.g. intro-only season polling)
// never overwrite unrelated capability state (chapters, credits, etc.).
func mergeSingleCapabilityState(prev, updated *db.MediaItem, capName string) {
	if prev == nil || updated == nil || !sameFileParts(prev.FileParts, updated.FileParts) {
		return
	}
	merged := slices.Clone(prev.Missing)
	if slices.Contains(updated.Missing, capName) {
		if !slices.Contains(merged, capName) {
			merged = append(merged, capName)
		}
	} else {
		merged = slices.DeleteFunc(merged, func(s string) bool { return s == capName })
	}
	updated.Missing = merged
	if len(updated.Missing) == 0 {
		updated.Status = "complete"
	} else {
		updated.Status = "pending"
	}
}

// reconcileReservation advances or releases the server's durable single-slot
// analysis reservation. It never silently releases a slot while known work continues.
func (w *ServerWorker) reconcileReservation(ctx context.Context, cfg config.ScannerConfig) {
	w.coordMu.Lock()
	defer w.coordMu.Unlock()

	res, err := w.db.GetAnalysisReservation(w.rec.ID)
	if err != nil {
		return
	}
	if res == nil {
		// Reconcile any orphaned season active_operation_id after restart when no
		// live server reservation exists.
		_, _ = w.db.ClearOrphanSeasonBatches(w.rec.ID)
		return
	}
	if res.Provider == "mpg" {
		w.reconcileMPGReservation(ctx, cfg, res)
		return
	}

	now := w.now().Unix()
	acts, actErr := w.checkFreshActivity(ctx)
	w.recordReservationDiag(res.OperationID, acts, actErr)
	if actErr != nil {
		w.recordReservationPollErr(res.OperationID)
		if res.CompleteDeadlineAt > 0 && now >= res.CompleteDeadlineAt {
			res.Lifecycle = "unresolved"
			res.Detail = "Overdue past completion deadline; Plex activity check unavailable: " + actErr.Error()
		} else {
			res.Detail = "Waiting for Plex activity check: " + actErr.Error()
		}
		_ = w.db.UpdateAnalysisReservation(*res)
		w.bumpVersion(false)
		return
	}
	w.clearReservationPollErr(res.OperationID)

	item, _ := w.db.GetItem(w.rec.ID, res.ItemKey)
	matched := false
	matchedDetail := ""
	for _, a := range acts {
		if activityMatchesReservation(a, res, item) {
			matched = true
			matchedDetail = strings.TrimSpace(a.Title)
			if a.Subtitle != "" {
				matchedDetail = strings.TrimSpace(matchedDetail + " — " + a.Subtitle)
			}
			break
		}
	}

	if matched {
		res.Lifecycle = "running"
		if res.StartedAt == 0 {
			res.StartedAt = now
		}
		res.LastSeenAt = now
		if matchedDetail != "" {
			res.Detail = matchedDetail
		}
		if res.CompleteDeadlineAt > 0 && now >= res.CompleteDeadlineAt {
			if res.Detail != "" {
				res.Detail += " (overdue past completion deadline)"
			} else {
				res.Detail = "Overdue past completion deadline; Plex activity still running"
			}
		}
		w.mu.Lock()
		delete(w.lastVerifyMissing, res.OperationID)
		w.mu.Unlock()
		_ = w.db.UpdateAnalysisReservation(*res)
		w.bumpVersion(false)
		return
	}

	switch res.Lifecycle {
	case "reserved":
		// Process stopped after reserving and before recording HTTP submission.
		// Reconcile via fresh metadata rather than silently assuming success.
		w.finishPlexReservation(ctx, cfg, res, "uncertain: process restarted before submission acknowledgement")
	case "submitted":
		// Some Plex operations (e.g. deep_analysis PUT /analyze?deep=1) complete
		// synchronously or without emitting a /activities entry. Probe exact
		// metadata after a short settle so verified results finish promptly
		// without waiting 45s or alarming accepted_unobserved.
		if now < res.StartDeadlineAt {
			if res.SubjectKind != "mpg_publication_analyze" && res.Capability != "intro" && res.SubmittedAt > 0 && now-res.SubmittedAt >= 5 {
				w.mu.Lock()
				lastCheck := w.lastVerifyMissing[res.OperationID]
				shouldProbe := lastCheck == 0 || now-lastCheck >= 10
				if shouldProbe {
					if w.lastVerifyMissing == nil {
						w.lastVerifyMissing = map[string]int64{}
					}
					w.lastVerifyMissing[res.OperationID] = now
				}
				w.mu.Unlock()
				if shouldProbe && w.tryCompleteReservation(ctx, cfg, res) {
					return
				}
			}
			res.Detail = "Accepted by Plex; awaiting activity appearance"
			_ = w.db.UpdateAnalysisReservation(*res)
			return
		}
		if res.SubjectKind == "mpg_publication_analyze" {
			w.finishPublishedAnalyzeReservation(ctx, cfg, res)
			return
		}
		w.finishPlexReservation(ctx, cfg, res, "never_started: accepted_unobserved: Plex accepted "+res.Capability+" request but no matching activity was observed before start deadline")
	case "running":
		res.Lifecycle = "verifying"
		res.Detail = "Activity ended; verifying Plex metadata"
		w.mu.Lock()
		if w.lastVerifyMissing == nil {
			w.lastVerifyMissing = map[string]int64{}
		}
		w.lastVerifyMissing[res.OperationID] = now
		w.mu.Unlock()
		_ = w.db.UpdateAnalysisReservation(*res)
		if w.tryCompleteReservation(ctx, cfg, res) {
			return
		}
		if w.verifyGrace <= 0 {
			// Wait one more reconcile tick when verifyGrace is 0 unless caller invokes again.
			return
		}
	case "verifying":
		if w.tryCompleteReservation(ctx, cfg, res) {
			return
		}
		w.mu.Lock()
		since := w.lastVerifyMissing[res.OperationID]
		w.mu.Unlock()
		if since == 0 {
			since = res.UpdatedAt
		}
		if now-since >= int64(w.verifyGrace/time.Second) {
			if res.SubjectKind == "mpg_publication_analyze" {
				w.finishPublishedAnalyzeReservation(ctx, cfg, res)
				return
			}
			w.finishPlexReservation(ctx, cfg, res, "")
		}
	default:
		if res.SubjectKind == "mpg_publication_analyze" {
			w.finishPublishedAnalyzeReservation(ctx, cfg, res)
			return
		}
		w.finishPlexReservation(ctx, cfg, res, "never_started: unexpected reservation lifecycle "+res.Lifecycle)
	}
}

// tryCompleteReservation performs a read-only metadata check and releases the slot
// immediately if the target capability is now verified on the exact reserved part
// and unchanged local file.
func (w *ServerWorker) tryCompleteReservation(ctx context.Context, cfg config.ScannerConfig, res *db.AnalysisReservation) bool {
	if res.Capability == "intro" && res.SeasonKey != "" {
		// Wait for full finishPlexReservation to refresh all season members together.
		return false
	}
	if ok, _ := reservationFileUnchanged(res); !ok {
		return false
	}
	inspectOpts := media.InspectOptions{VerifyChapters: res.Capability == "chapters"}
	if inspectOpts.VerifyChapters && res.PartKey != "" {
		inspectOpts.TargetPartMatcher = func(p db.MediaFilePart) bool { return p.Key == res.PartKey }
	}
	inspectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	updated, err := w.inspectItem(inspectCtx, res.RatingKey, res.Library, inspectOpts)
	cancel()
	if err != nil || updated == nil || updated.RatingKey != res.RatingKey {
		return false
	}
	// Recheck after InspectItem in case the file was replaced during inspection.
	if ok, _ := reservationFileUnchanged(res); !ok {
		return false
	}
	disabled := w.db.GetDisabledCapsMap(w.rec.ID)[res.Library]
	modes := w.db.GetCapModesMap(w.rec.ID)[res.Library]
	updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
	verified, partMissing := plexPartVerified(updated, res.Capability, res.PartKey)
	if partMissing || !verified {
		return false
	}
	if res.SubjectKind == "mpg_publication_analyze" {
		w.finishPublishedAnalyzeReservation(ctx, cfg, res)
		return true
	}
	w.finishPlexReservation(ctx, cfg, res, "")
	return true
}

func (w *ServerWorker) finishPlexReservation(ctx context.Context, cfg config.ScannerConfig, res *db.AnalysisReservation, forceErr string) {
	now := w.now().Unix()
	diag := w.takeReservationDiag(res.OperationID)
	disabled := w.db.GetDisabledCapsMap(w.rec.ID)[res.Library]
	modes := w.db.GetCapModesMap(w.rec.ID)[res.Library]
	defer func() {
		w.mu.Lock()
		delete(w.lastVerifyMissing, res.OperationID)
		w.mu.Unlock()
		_ = w.db.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)
		w.bumpVersion(true)
	}()

	if res.Capability == "intro" && res.SeasonKey != "" {
		w.finishSeasonIntroReservation(ctx, cfg, res, disabled, modes, forceErr, now, diag)
		return
	}

	item, _ := w.db.GetItem(w.rec.ID, res.ItemKey)
	if ok, reason := reservationFileUnchanged(res); !ok {
		detail := "failed: " + reason + " (requires fresh inspection)"
		if p, pErr := w.db.AnalysisProgress(w.rec.ID, res.ItemKey, res.FileVersion); pErr == nil {
			delete(p.Caps, res.Capability)
			_ = w.db.SaveAnalysisProgress(w.rec.ID, res.ItemKey, p)
		}
		if item != nil {
			_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", max(1, item.Attempts), now+60, detail, item.Missing)
		}
		w.db.AddEvent(w.rec.ID, "warning", "scan", fmt.Sprintf("%s — %s", res.ItemKey, detail))
		return
	}

	inspectOpts := media.InspectOptions{VerifyChapters: res.Capability == "chapters"}
	if inspectOpts.VerifyChapters && res.PartKey != "" {
		inspectOpts.TargetPartMatcher = func(p db.MediaFilePart) bool { return p.Key == res.PartKey }
	}
	inspectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	updated, err := w.inspectItem(inspectCtx, res.RatingKey, res.Library, inspectOpts)
	cancel()
	if err != nil || updated == nil || updated.RatingKey != res.RatingKey {
		detail := "unknown: Plex metadata unavailable after " + res.Capability
		if err != nil {
			detail += ": " + err.Error()
		}
		if forceErr != "" {
			detail = forceErr
		}
		if item != nil {
			_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", item.Attempts, now+120, detail, item.Missing)
		}
		w.db.AddEvent(w.rec.ID, "warning", "scan", fmt.Sprintf("%s — %s", res.ItemKey, detail))
		return
	}

	// Recheck local file identity after inspection so a replacement during
	// InspectItem cannot inherit stale Plex metadata.
	if ok, reason := reservationFileUnchanged(res); !ok {
		detail := "failed: " + reason + " (requires fresh inspection)"
		if p, pErr := w.db.AnalysisProgress(w.rec.ID, res.ItemKey, res.FileVersion); pErr == nil {
			delete(p.Caps, res.Capability)
			_ = w.db.SaveAnalysisProgress(w.rec.ID, res.ItemKey, p)
		}
		if item != nil {
			_ = w.db.MarkItemResult(w.rec.ID, item.Key, "retry", max(1, item.Attempts), now+60, detail, item.Missing)
		}
		w.db.AddEvent(w.rec.ID, "warning", "scan", fmt.Sprintf("%s — %s", res.ItemKey, detail))
		return
	}

	if res.Capability != "chapters" {
		preserveUncheckedChapters(item, updated)
	}
	updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
	p, _ := w.db.AnalysisProgress(w.rec.ID, updated.Key, res.FileVersion)
	a := p.Caps[res.Capability]
	verified, partMissing := plexPartVerified(updated, res.Capability, res.PartKey)
	if partMissing {
		detail := "failed: Plex part changed during " + res.Capability + " analysis (requires fresh inspection)"
		delete(p.Caps, res.Capability)
		_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)
		if item != nil {
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "retry", max(1, item.Attempts), now+60, detail, item.Missing)
		} else {
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "retry", 1, now+60, detail, updated.Missing)
		}
		w.db.AddEvent(w.rec.ID, "warning", "scan", fmt.Sprintf("%s — %s", updated.Title, detail))
		return
	}

	_ = w.db.UpsertItems(w.rec.ID, []db.MediaItem{*updated})
	if verified {
		delete(p.Caps, res.Capability)
		_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)
		if len(updated.Missing) == 0 {
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "complete", max(0, itemAttempts(item)), 0, "", updated.Missing)
			w.db.AddEvent(w.rec.ID, "info", "scan", fmt.Sprintf("Verified %s for %s", res.Capability, updated.Title))
		} else {
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "pending", max(0, itemAttempts(item)), 0, "Verified "+res.Capability+"; awaiting remaining: "+strings.Join(updated.Missing, ", "), updated.Missing)
		}
		return
	}

	// Capability is still missing after Plex finished or deadline expired.
	// Activity disappearance without a positive terminal result remains unresolved
	// rather than asserting confirmed no_match without evidence.
	var detail string
	switch {
	case partMissing:
		detail = "failed: Plex part changed during " + res.Capability + " analysis (requires fresh inspection)"
	case forceErr != "":
		detail = forceErr
	case res.StartedAt == 0:
		detail = "never_started: " + res.Capability + " had no observed Plex activity"
	case capabilitySupportsNoMatch(res.Capability):
		detail = "unresolved: " + res.Capability + " not present after Plex activity ended"
	default:
		detail = "failed: " + res.Capability + " not present after Plex activity completed"
	}
	a.Error = detail
	if p.Caps == nil {
		p.Caps = map[string]db.CapabilityAttempt{}
	}
	p.Caps[res.Capability] = a
	_ = w.db.SaveAnalysisProgress(w.rec.ID, updated.Key, p)

	status := "retry"
	attempts := itemAttempts(item)
	backoff := int64(min(cfg.RetryMaxSeconds, max(120, cfg.RetryInitialSeconds)*(1<<max(0, min(a.Attempts-1, 6)))))
	nextRetry := now + backoff
	if a.Attempts >= cfg.MaxAttempts {
		if w.hasRemainingRunnableCaps(updated, res.PartKey, res.Capability, p, cfg, disabled, modes) {
			// Exhaust only the failed capability; keep the item pending so
			// independent capabilities (loudness, voice, previews, etc.) still run.
			status = "pending"
			nextRetry = now
		} else {
			status = "exhausted"
			nextRetry = 0
		}
	}
	_ = w.db.MarkItemResult(w.rec.ID, updated.Key, status, max(attempts, a.Attempts), nextRetry, detail, updated.Missing)
	w.db.AddEvent(w.rec.ID, "warning", "scan", fmt.Sprintf("%s — %s", updated.Title, detail))
}

// scopedMissingForPart returns the evaluated missing capabilities for the exact
// reserved part when multiple parts exist, or the item's missing capabilities
// for single-part items.
func scopedMissingForPart(updated *db.MediaItem, partKey string, cfg config.ScannerConfig, disabled []string, modes map[string]string) []string {
	if updated == nil {
		return nil
	}
	if len(updated.FileParts) > 1 && partKey != "" {
		for _, fp := range updated.FileParts {
			if fp.Key == partKey {
				if view, ok := versionView(updated, fp); ok {
					_, miss := evaluateItemStatus(*view, cfg, disabled, modes)
					return miss
				}
				break
			}
		}
	}
	return updated.Missing
}

// hasRemainingRunnableCaps returns true if at least one capability other than
// exhaustedCap is still missing on the target version and can still progress
// (attempts < MaxAttempts, or has a pending/published checkpoint, or an
// unexhausted season intro batch).
func (w *ServerWorker) hasRemainingRunnableCaps(updated *db.MediaItem, partKey, exhaustedCap string, p db.AnalysisProgress, cfg config.ScannerConfig, disabled []string, modes map[string]string) bool {
	missing := scopedMissingForPart(updated, partKey, cfg, disabled, modes)
	for _, otherCap := range missing {
		if otherCap == exhaustedCap {
			continue
		}
		if otherCap == "intro" && updated.SeasonKey != "" {
			batch, err := w.db.GetSeasonBatch(w.rec.ID, updated.Library, updated.SeasonKey)
			if err != nil || batch == nil || !batch.Exhausted {
				return true
			}
			continue
		}
		oa := p.Caps[otherCap]
		if oa.PublishedAt > 0 || oa.PendingJobID != "" || oa.Attempts < cfg.MaxAttempts {
			return true
		}
	}
	return false
}

func (w *ServerWorker) finishSeasonIntroReservation(ctx context.Context, cfg config.ScannerConfig, res *db.AnalysisReservation, disabled []string, modes map[string]string, forceErr string, now int64, diag reservationDiag) {
	members, err := w.db.SeasonMembers(w.rec.ID, res.Library, res.SeasonKey)
	if err != nil {
		return
	}
	outcome := "observed_no_markers"
	missingDetail := "unresolved: intro not present after season activity ended"
	if res.StartedAt == 0 {
		switch {
		case diag.TelemetryErrors > 0:
			outcome = "telemetry_unavailable"
			missingDetail = "telemetry_unavailable: Plex /activities errored during intro wait"
		case len(diag.ObservedActivities) > 0:
			outcome = "unrelated_activity"
			missingDetail = "never_started: no matching intro activity before deadline (observed unrelated: " + strings.Join(diag.ObservedActivities, "; ") + ")"
		case forceErr != "":
			if res.SubmittedAt > 0 {
				outcome = "accepted_unobserved"
			} else {
				outcome = "no_activity"
			}
			missingDetail = forceErr
		case res.SubmittedAt > 0:
			outcome = "accepted_unobserved"
			missingDetail = "never_started: Plex accepted intro request but no matching activity was observed before deadline"
		default:
			outcome = "no_activity"
			missingDetail = "never_started: intro had no observed season activity"
		}
	} else if forceErr != "" {
		missingDetail = forceErr
	}
	// Build pre-dispatch baseline lookup when persisted on the reservation.
	baselineByKey := make(map[string]db.SeasonMemberBaseline, len(res.Baseline))
	for _, b := range res.Baseline {
		baselineByKey[b.ItemKey] = b
	}
	introDisabled := cfg.RespectPlexLibrarySettings && !cfg.PreviewProvider.EnabledForCapability(res.Library, "intro") &&
		(slices.Contains(disabled, "intro") || modes["intro"] == "disabled")

	anyMissingIntro := false
	alreadyVerified := 0
	newlyVerified := 0
	remainingMissing := 0
	unknownMembers := 0
	for _, m := range members {
		base, hasBase := baselineByKey[m.Key]
		// Validate member file/part separately so a changed member never inherits
		// stale season analysis evidence.
		if m.Key == res.ItemKey {
			if ok, reason := reservationFileUnchanged(res); !ok {
				anyMissingIntro = true
				unknownMembers++
				_ = w.db.MarkItemResult(w.rec.ID, m.Key, "retry", max(1, m.Attempts), now+60, "failed: "+reason+" (requires fresh inspection)", m.Missing)
				continue
			}
		}
		inspectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		updated, iErr := w.inspectItem(inspectCtx, m.RatingKey, m.Library, media.InspectOptions{VerifyChapters: false})
		cancel()
		if iErr != nil || updated == nil || updated.RatingKey != m.RatingKey {
			anyMissingIntro = true
			unknownMembers++
			continue
		}
		if m.Key == res.ItemKey {
			if ok, reason := reservationFileUnchanged(res); !ok {
				anyMissingIntro = true
				unknownMembers++
				_ = w.db.MarkItemResult(w.rec.ID, m.Key, "retry", max(1, m.Attempts), now+60, "failed: "+reason+" (requires fresh inspection)", m.Missing)
				continue
			}
		}
		// Require a persisted pre-dispatch baseline AND complete, non-empty part
		// identity (key, path, size) before crediting any marker so unknown,
		// missing, or changed siblings always require fresh inspection.
		if !hasBase {
			anyMissingIntro = true
			unknownMembers++
			_ = w.db.MarkItemResult(w.rec.ID, m.Key, "retry", max(1, m.Attempts), now+60, "failed: missing season baseline identity (requires fresh inspection)", m.Missing)
			continue
		}
		expectedParts := base.Parts
		if len(expectedParts) == 0 {
			expectedParts = m.FileParts
		}
		partReplaced := len(expectedParts) == 0 || len(updated.FileParts) == 0 || !sameFileParts(expectedParts, updated.FileParts)
		if !partReplaced && len(base.PartKeys) > 0 {
			for _, expectedKey := range base.PartKeys {
				found := false
				for _, curPart := range updated.FileParts {
					if curPart.Key == expectedKey {
						found = true
						break
					}
				}
				if !found {
					partReplaced = true
					break
				}
			}
		}
		if partReplaced {
			anyMissingIntro = true
			unknownMembers++
			_ = w.db.MarkItemResult(w.rec.ID, m.Key, "retry", max(1, m.Attempts), now+60, "failed: Plex part changed during intro analysis (requires fresh inspection)", m.Missing)
			continue
		}
		// Intro-only reconciliation updates intro state alone on unchanged members,
		// preserving unrelated capability state (chapters, credits, etc.) without
		// transferring evidence across siblings or changed versions.
		updated.Status, updated.Missing = evaluateItemStatus(*updated, cfg, disabled, modes)
		mergeSingleCapabilityState(&m, updated, "intro")
		_ = w.db.UpsertItems(w.rec.ID, []db.MediaItem{*updated})
		if slices.Contains(updated.Missing, "intro") {
			anyMissingIntro = true
			remainingMissing++
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, "pending", m.Attempts, now+60, missingDetail, updated.Missing)
		} else {
			// Separate already-verified siblings from genuinely newly-verified members.
			// Never infer new work from a disabled capability or a missing baseline.
			switch {
			case introDisabled:
				unknownMembers++
			case hasBase && base.MissingIntro:
				newlyVerified++
			case hasBase && !base.MissingIntro:
				alreadyVerified++
			case !slices.Contains(m.Missing, "intro"):
				alreadyVerified++
			default:
				// No persisted pre-dispatch baseline for a member that now has intro.
				unknownMembers++
			}
			status := "complete"
			detail := ""
			if len(updated.Missing) > 0 {
				status = "pending"
				detail = "Verified intro; awaiting remaining: " + strings.Join(updated.Missing, ", ")
			}
			_ = w.db.MarkItemResult(w.rec.ID, updated.Key, status, m.Attempts, 0, detail, updated.Missing)
		}
	}
	// Preserve activity observation (outcome) and metadata progress as independent
	// fields. Never overwrite no_activity/unrelated_activity/telemetry_unavailable
	// because of pre-existing verified siblings.
	metadataProgress := "none"
	switch {
	case newlyVerified > 0:
		metadataProgress = "partial"
		if !anyMissingIntro && unknownMembers == 0 {
			metadataProgress = "complete"
		}
	case unknownMembers > 0:
		metadataProgress = "unknown"
	}
	if res.StartedAt > 0 && newlyVerified > 0 {
		if !anyMissingIntro && unknownMembers == 0 {
			outcome = "observed_verified"
		} else {
			outcome = "observed_partial"
		}
	}
	slog.Info("season intro reconciliation",
		"server_id", w.rec.ID,
		"op_id", res.OperationID,
		"season_key", res.SeasonKey,
		"request_at", res.SubmittedAt,
		"deadline_at", res.StartDeadlineAt,
		"started_at", res.StartedAt,
		"observed_activities", diag.ObservedActivities,
		"telemetry_errors", diag.TelemetryErrors,
		"already_verified", alreadyVerified,
		"newly_verified", newlyVerified,
		"remaining_missing", remainingMissing,
		"unknown_members", unknownMembers,
		"metadata_progress", metadataProgress,
		"outcome", outcome,
	)

	batch, err := w.db.GetSeasonBatch(w.rec.ID, res.Library, res.SeasonKey)
	if err != nil || batch == nil {
		return
	}
	batch.ActiveOperationID = ""
	if !anyMissingIntro {
		batch.Exhausted = false
		batch.ExhaustedFingerprint = ""
		batch.PendingFingerprint = ""
		batch.Attempts = 0
		batch.NextRetryAt = 0
		batch.LastError = ""
	} else if batch.PendingFingerprint != "" {
		// Membership changed during active work: allow one follow-up on next pass.
		batch.Exhausted = false
		batch.ExhaustedFingerprint = ""
		batch.NextRetryAt = 0
		batch.PendingFingerprint = ""
	} else if batch.Attempts >= cfg.MaxAttempts {
		batch.Exhausted = true
		batch.ExhaustedFingerprint = batch.Fingerprint
		batch.NextRetryAt = 0
		batch.LastError = missingDetail
		for _, m := range members {
			cur, _ := w.db.GetItem(w.rec.ID, m.Key)
			if cur != nil && slices.Contains(cur.Missing, "intro") {
				mp, _ := w.db.AnalysisProgress(w.rec.ID, cur.Key, analysisVersion(cur, nil))
				if w.hasRemainingRunnableCaps(cur, "", "intro", mp, cfg, disabled, modes) {
					_ = w.db.MarkItemResult(w.rec.ID, cur.Key, "pending", cur.Attempts, now, batch.LastError, cur.Missing)
				} else {
					_ = w.db.MarkItemResult(w.rec.ID, cur.Key, "exhausted", max(cur.Attempts, batch.Attempts), 0, batch.LastError, cur.Missing)
				}
			}
		}
	} else {
		backoff := int64(min(cfg.RetryMaxSeconds, max(120, cfg.RetryInitialSeconds)*(1<<max(0, min(batch.Attempts-1, 6)))))
		batch.NextRetryAt = now + backoff
		batch.LastError = missingDetail
	}
	_ = w.db.UpsertSeasonBatch(*batch)
}

func itemAttempts(item *db.MediaItem) int {
	if item == nil {
		return 0
	}
	return item.Attempts
}
