package engine

import (
	"context"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

func seasonOutcome(res *db.AnalysisReservation, diag reservationDiag, forceErr string) (string, string) {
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
	return outcome, missingDetail
}

func (w *ServerWorker) inspectSeasonMember(ctx context.Context, res *db.AnalysisReservation, m db.MediaItem, base db.SeasonMemberBaseline, hasBase bool, now int64) *db.MediaItem {
	// Validate member file/part separately so a changed member never inherits
	// stale season analysis evidence.
	if m.Key == res.ItemKey {
		if ok, reason := reservationFileUnchanged(res); !ok {
			_ = w.db.MarkItemResult(w.rec.ID, m.Key, "retry", max(1, m.Attempts), now+60, "failed: "+reason+" (requires fresh inspection)", m.Missing)
			return nil
		}
	}
	inspectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	updated, iErr := w.inspectItem(inspectCtx, m.RatingKey, m.Library, media.InspectOptions{VerifyChapters: false})
	cancel()
	if iErr != nil || updated == nil || updated.RatingKey != m.RatingKey {
		return nil
	}
	if m.Key == res.ItemKey {
		if ok, reason := reservationFileUnchanged(res); !ok {
			_ = w.db.MarkItemResult(w.rec.ID, m.Key, "retry", max(1, m.Attempts), now+60, "failed: "+reason+" (requires fresh inspection)", m.Missing)
			return nil
		}
	}
	// Require a persisted pre-dispatch baseline AND complete, non-empty part
	// identity (key, path, size) before crediting any marker so unknown,
	// missing, or changed siblings always require fresh inspection.
	if !hasBase {
		_ = w.db.MarkItemResult(w.rec.ID, m.Key, "retry", max(1, m.Attempts), now+60, "failed: missing season baseline identity (requires fresh inspection)", m.Missing)
		return nil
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
		_ = w.db.MarkItemResult(w.rec.ID, m.Key, "retry", max(1, m.Attempts), now+60, "failed: Plex part changed during intro analysis (requires fresh inspection)", m.Missing)
		return nil
	}
	return updated
}
