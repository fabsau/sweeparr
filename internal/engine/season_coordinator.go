package engine

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

// seasonFingerprintFromIdentities builds a deterministic, order-independent
// SHA-256 over the season's complete member catalog identities and full set of
// active upload identities. Duplicate identities, selection order, multi-part
// views, and queue status changes do not alter the fingerprint.
func seasonFingerprintFromIdentities(members []db.MediaItem, identities map[string][]string) string {
	lines := make([]string, 0, len(members))
	seen := make(map[string]struct{}, len(members))
	for _, m := range members {
		key := m.Key
		if key == "" {
			key = m.Library + ":" + m.RatingKey
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		partTokens := make([]string, 0, len(m.FileParts))
		seenPart := make(map[string]struct{}, len(m.FileParts))
		for _, fp := range m.FileParts {
			tok := fmt.Sprintf("%s|%s|%d", fp.Key, fp.Path, fp.Size)
			if _, ok := seenPart[tok]; !ok {
				seenPart[tok] = struct{}{}
				partTokens = append(partTokens, tok)
			}
		}
		if len(partTokens) == 0 && len(m.Parts) > 0 {
			for _, p := range m.Parts {
				if _, ok := seenPart[p]; !ok {
					seenPart[p] = struct{}{}
					partTokens = append(partTokens, p)
				}
			}
		}
		sort.Strings(partTokens)
		var ids []string
		seenID := map[string]struct{}{}
		for _, id := range identities[key] {
			if id == "" {
				continue
			}
			if _, ok := seenID[id]; !ok {
				seenID[id] = struct{}{}
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		lines = append(lines, fmt.Sprintf("%s|%s|%s|%s", m.RatingKey, m.SeasonKey, strings.Join(partTokens, ","), strings.Join(ids, ",")))
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return fmt.Sprintf("%x", sum)
}

// seasonFingerprint builds a deterministic, order-independent SHA-256 over the
// season's known member metadata identities (rating keys, part keys/paths/sizes,
// and upload identities). It never opens media files to hash contents.
func seasonFingerprint(members []db.MediaItem, extraJobs []db.UploadJob) string {
	jobIDs := make(map[string][]string)
	for _, j := range extraJobs {
		if j.Identity != "" {
			jobIDs[j.ItemKey] = append(jobIDs[j.ItemKey], j.Identity)
		}
	}
	return seasonFingerprintFromIdentities(members, jobIDs)
}

// matchesLegacySeasonFingerprint detects an existing batch whose stored
// fingerprint was produced by an earlier build that mixed transient upload_jobs
// identities (single-member or full-active set) into the season fingerprint.
// Upgrading such a batch in place preserves attempts, exhaustion, and deadlines
// across ordinary sibling uploads, cleanup, and restarts.
func matchesLegacySeasonFingerprint(storedFP string, members []db.MediaItem, fullIDs map[string][]string) bool {
	if storedFP == "" || len(fullIDs) == 0 {
		return false
	}
	if storedFP == seasonFingerprintFromIdentities(members, fullIDs) {
		return true
	}
	for itemKey, ids := range fullIDs {
		if storedFP == seasonFingerprintFromIdentities(members, map[string][]string{itemKey: ids}) {
			return true
		}
		for _, id := range ids {
			if storedFP == seasonFingerprintFromIdentities(members, map[string][]string{itemKey: {id}}) {
				return true
			}
		}
	}
	return false
}

type seasonIntroDecision struct {
	ready       bool
	deferFor    int64
	reason      string
	noMatch     bool
	fingerprint string
	batch       *db.SeasonAnalysisBatch
}

// evaluateSeasonIntro coordinates intro detection per (server, library, season_key).
// Missing season keys never group unrelated episodes or shows.
func (w *ServerWorker) evaluateSeasonIntro(current *db.MediaItem, cfg config.ScannerConfig, jobs []db.UploadJob, now time.Time) (seasonIntroDecision, error) {
	if current.SeasonKey == "" {
		return seasonIntroDecision{ready: true}, nil
	}
	members, err := w.db.SeasonMembers(w.rec.ID, current.Library, current.SeasonKey)
	if err != nil {
		return seasonIntroDecision{}, err
	}
	// Merge freshly inspected current episode into the season catalog snapshot
	// without shrinking a multi-part catalog entry to a single-part versionView.
	replaced := false
	for i := range members {
		if members[i].Key == current.Key {
			if len(current.FileParts) >= len(members[i].FileParts) {
				members[i] = *current
			}
			replaced = true
			break
		}
	}
	if !replaced {
		members = append(members, *current)
	}
	// Compute the season fingerprint strictly from durable Plex catalog member
	// and part identities so ordinary sibling upload completion, local cleanup,
	// history pruning, and restarts never clear the season retry budget.
	// Genuine equal-size local replacements invalidate the batch via ReconcileVersion.
	fp := seasonFingerprintFromIdentities(members, nil)
	batch, err := w.db.GetSeasonBatch(w.rec.ID, current.Library, current.SeasonKey)
	if err != nil {
		return seasonIntroDecision{}, err
	}
	// Silently upgrade legacy upload-identity fingerprints on unchanged seasons
	// so existing affected batches recover automatically without resetting budget or deadlines.
	if batch != nil && batch.Fingerprint != "" && batch.Fingerprint != fp {
		allIDs, idErr := w.db.SeasonUploadIdentities(w.rec.ID, current.Library, current.SeasonKey)
		if idErr == nil {
			if allIDs == nil {
				allIDs = map[string][]string{}
			}
			for _, j := range jobs {
				if j.Identity != "" && j.ItemKey != "" && !slices.Contains(allIDs[j.ItemKey], j.Identity) {
					allIDs[j.ItemKey] = append(allIDs[j.ItemKey], j.Identity)
				}
			}
			if matchesLegacySeasonFingerprint(batch.Fingerprint, members, allIDs) {
				oldFP := batch.Fingerprint
				batch.Fingerprint = fp
				if batch.Exhausted && batch.ExhaustedFingerprint == oldFP {
					batch.ExhaustedFingerprint = fp
				}
				if err := w.db.UpsertSeasonBatch(*batch); err != nil {
					return seasonIntroDecision{}, err
				}
			}
		}
	}
	nowUnix := now.Unix()
	quietSec := int64(w.seasonQuietWindow / time.Second)
	maxWaitSec := int64(w.seasonMaxWait / time.Second)
	if maxWaitSec < quietSec {
		maxWaitSec = quietSec
	}

	if batch == nil {
		b := db.SeasonAnalysisBatch{
			ServerID:     w.rec.ID,
			Library:      current.Library,
			SeasonKey:    current.SeasonKey,
			Fingerprint:  fp,
			FirstSeenAt:  nowUnix,
			LastChangeAt: nowUnix,
			QuietUntil:   nowUnix + quietSec,
			MaxWaitUntil: nowUnix + maxWaitSec,
		}
		if err := w.db.UpsertSeasonBatch(b); err != nil {
			return seasonIntroDecision{}, err
		}
		if quietSec > 0 && nowUnix < b.QuietUntil {
			return seasonIntroDecision{
				ready:       false,
				deferFor:    max(1, min(30, b.QuietUntil-nowUnix)),
				reason:      "Coalescing season intro batch",
				fingerprint: fp,
				batch:       &b,
			}, nil
		}
		return seasonIntroDecision{ready: true, fingerprint: fp, batch: &b}, nil
	}

	// Active operation for this season: coalesce membership changes into one follow-up.
	if batch.ActiveOperationID != "" {
		if batch.Fingerprint != fp && batch.PendingFingerprint != fp {
			batch.PendingFingerprint = fp
			batch.LastChangeAt = nowUnix
			_ = w.db.UpsertSeasonBatch(*batch)
		}
		return seasonIntroDecision{
			ready:       false,
			deferFor:    30,
			reason:      "Season intro analysis already in progress",
			fingerprint: fp,
			batch:       batch,
		}, nil
	}

	// Membership or file version changed: invalidate stale exhaustion/attempts.
	// Only start a new coalescing window when no window is active or the
	// previous window already dispatched a request (LastRequestedAt >= FirstSeenAt);
	// a prior generation's older LastRequestedAt must never extend the current MaxWaitUntil.
	if batch.Fingerprint != fp {
		newWindow := batch.FirstSeenAt == 0 || batch.Exhausted || (batch.LastRequestedAt > 0 && batch.LastRequestedAt >= batch.FirstSeenAt)
		batch.Fingerprint = fp
		batch.PendingFingerprint = ""
		batch.Exhausted = false
		batch.ExhaustedFingerprint = ""
		batch.Attempts = 0
		batch.NextRetryAt = 0
		batch.LastError = ""
		batch.LastChangeAt = nowUnix
		if newWindow {
			batch.FirstSeenAt = nowUnix
			batch.MaxWaitUntil = nowUnix + maxWaitSec
		}
		batch.QuietUntil = min(nowUnix+quietSec, batch.MaxWaitUntil)
		if err := w.db.UpsertSeasonBatch(*batch); err != nil {
			return seasonIntroDecision{}, err
		}
	}

	if batch.Exhausted && batch.ExhaustedFingerprint == fp {
		if batch.Attempts == cfg.MaxAttempts && localRecoveryDue(jobs, batch.LastRequestedAt, nowUnix) {
			// Keep the exhausted flag until fresh marker evidence arrives.
			// Persisting LastRequestedAt before dispatch protects all siblings.
			return seasonIntroDecision{ready: true, fingerprint: fp, batch: batch}, nil
		}
		reason := "exhausted: intro attempts reached limit for unchanged season"
		if batch.LastError != "" {
			reason = batch.LastError
		}
		return seasonIntroDecision{
			noMatch:     true,
			reason:      reason,
			fingerprint: fp,
			batch:       batch,
		}, nil
	}

	if quietSec > 0 && nowUnix < batch.QuietUntil && nowUnix < batch.MaxWaitUntil {
		return seasonIntroDecision{
			ready:       false,
			deferFor:    max(1, min(30, batch.QuietUntil-nowUnix)),
			reason:      "Coalescing season intro batch",
			fingerprint: fp,
			batch:       batch,
		}, nil
	}

	if batch.NextRetryAt > nowUnix {
		return seasonIntroDecision{
			ready:       false,
			deferFor:    max(1, min(300, batch.NextRetryAt-nowUnix)),
			reason:      "Awaiting season intro retry backoff",
			fingerprint: fp,
			batch:       batch,
		}, nil
	}

	return seasonIntroDecision{ready: true, fingerprint: fp, batch: batch}, nil
}
