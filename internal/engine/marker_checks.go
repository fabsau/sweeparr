package engine

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

// Plex has no explicit negative marker flag. Only credit an acknowledged
// detector run observed from submission through the quiet verification period.
// An interrupted observation (including a worker restart) is inconclusive.
func (d *reservationDiag) observeMarker(acts []media.ActivityInfo, res *db.AnalysisReservation, item *db.MediaItem) {
	for _, act := range acts {
		if !activityMatchesReservation(act, res, item) {
			if d.markerUUID != "" && d.markerUUID == act.UUID {
				d.ambiguous = true
			}
			continue
		}
		kind := strings.TrimPrefix(strings.ToLower(act.Type), "media.generate.")
		specific := false
		switch res.Capability {
		case "intro":
			specific = kind == "intro" || kind == "intros"
		case "credits":
			specific = kind == "credits" || kind == "credit"
		case "ads":
			specific = kind == "ads" || kind == "addetect" || kind == "commercials" || kind == "commercial"
		}
		sub := strings.TrimSpace(act.Subtitle)
		exact := strings.EqualFold(sub, activityMatchLabel(item))
		if res.SubjectKind == "season" {
			exact = strings.EqualFold(sub, fmt.Sprintf("%s S%02d", item.GrandparentTitle, item.ParentIndex)) ||
				item.ParentTitle != "" && strings.EqualFold(sub, item.GrandparentTitle+" "+item.ParentTitle)
		}
		if act.Progress > 0 && act.Progress <= 100 {
			d.progressed = true
		}
		if !specific || !exact || strings.TrimSpace(act.UUID) == "" || d.markerUUID != "" && d.markerUUID != act.UUID {
			d.ambiguous = true
		}
		d.markerUUID = act.UUID
	}
}

func (d reservationDiag) markerEnded(res *db.AnalysisReservation, forceErr string, now int64) bool {
	return d.accepted && d.progressed && !d.ambiguous && d.markerUUID != "" && d.TelemetryErrors == 0 && forceErr == "" &&
		res.Provider == "plex" && res.Lifecycle == "verifying" && res.SubmittedAt > 0 && res.StartedAt >= res.SubmittedAt &&
		res.LastSeenAt >= res.StartedAt && (res.CompleteDeadlineAt == 0 || now < res.CompleteDeadlineAt)
}

func validMarkerPart(item *db.MediaItem, cap string) bool {
	if len(item.FileParts) != 1 || len(item.VersionMissing) > 1 || slices.Contains(item.InvalidMarkers, cap) {
		return false
	}
	part := item.FileParts[0]
	return part.Key != "" && part.Path != "" && part.Size > 0
}

// This checkpoint does not verify a marker or release a transfer. Both the
// scanner and uploader independently inspect the current file before using it.
func (w *ServerWorker) saveMarkerCheck(item *db.MediaItem, res *db.AnalysisReservation, version, season string, now int64) bool {
	cap := res.Capability
	if !validMarkerPart(item, cap) || !slices.Contains(item.Missing, cap) || item.Library != res.Library || cap == "intro" && season == "" {
		return false
	}
	jobs, err := w.db.UploadsForScan(w.rec.ID, item.Key)
	if err != nil || len(jobs) > 1 || version != analysisVersion(item, jobs) {
		return false
	}
	if len(jobs) == 1 {
		if jobs[0].Identity == "" || jobs[0].Path == "" {
			return false
		}
		if ok, _ := reservationFileUnchanged(&db.AnalysisReservation{FilePath: jobs[0].Path, FileIdentity: jobs[0].Identity}); !ok {
			return false
		}
	}
	p, err := w.db.AnalysisProgress(w.rec.ID, item.Key, version)
	if err != nil {
		return false
	}
	a := p.Caps[cap]
	a.Attempts = max(a.Attempts, res.Attempt)
	a.Requested = res.SubmittedAt
	a.Error = ""
	a.MarkerCheckedAt = now
	a.MarkerSeason = season
	p.Caps[cap] = a
	if err = w.db.SaveAnalysisProgress(w.rec.ID, item.Key, p); err != nil {
		return false
	}
	return w.db.MarkItemResult(w.rec.ID, item.Key, "pending", item.Attempts, 0, "Checked "+cap+" without a marker. Awaiting fresh inspection", item.Missing) == nil
}

func (w *ServerWorker) markerChecked(item *db.MediaItem, cap string, a db.CapabilityAttempt) bool {
	if a.Requested <= 0 || a.MarkerCheckedAt <= 0 || a.MarkerCheckedAt < a.Requested || a.Error != "" || !validMarkerPart(item, cap) {
		return false
	}
	if cap != "intro" {
		return true
	}
	if item.SeasonKey == "" || a.MarkerSeason == "" {
		return false
	}
	members, err := w.db.SeasonMembers(w.rec.ID, item.Library, item.SeasonKey)
	return err == nil && a.MarkerSeason == seasonFingerprintFromIdentities(members, nil)
}

// Explicit best-effort policy applies only to capabilities already attempted on
// this exact version. A timeout reading metadata never qualifies as evidence.
func (w *ServerWorker) optionalResults(current *db.MediaItem, cfg config.ScannerConfig, jobs []db.UploadJob) []string {
	optional := cfg.BestEffort[current.Library]
	if len(optional) == 0 && !slices.ContainsFunc(current.Missing, capabilitySupportsNoMatch) {
		return nil
	}
	p, err := w.db.AnalysisProgress(w.rec.ID, current.Key, analysisVersion(current, jobs))
	if err != nil {
		return nil
	}
	var omitted []string
	for _, cap := range current.Missing {
		a := p.Caps[cap]
		if capabilitySupportsNoMatch(cap) {
			if w.markerChecked(current, cap, a) {
				omitted = append(omitted, cap)
			}
			continue
		}
		if slices.Contains(optional, cap) && a.Attempts > 0 && a.Requested > 0 && time.Now().Unix()-a.Requested >= 60 {
			omitted = append(omitted, cap)
		}
	}
	return omitted
}

// After transfer the local identity is gone. Keep catalog status for the
// unchanged Plex part without ever using this projection at the upload gate.
func (w *ServerWorker) applyCatalogMarkerChecks(items []db.MediaItem) error {
	var keys []string
	for _, item := range items {
		if slices.ContainsFunc(item.Missing, capabilitySupportsNoMatch) {
			keys = append(keys, item.Key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	progress, err := w.db.CatalogProgress(w.rec.ID, keys)
	if err != nil {
		return err
	}
	seasons := map[string]string{}
	for i := range items {
		item := &items[i]
		p, ok := progress[item.Key]
		if !ok {
			continue
		}
		parts, _, _ := strings.Cut(p.Version, ":")
		if parts != analysisVersion(item, nil) {
			continue
		}
		item.Missing = slices.DeleteFunc(item.Missing, func(cap string) bool {
			a := p.Caps[cap]
			if !capabilitySupportsNoMatch(cap) || !validMarkerPart(item, cap) || a.MarkerCheckedAt <= 0 || a.Error != "" {
				return false
			}
			if cap != "intro" {
				return true
			}
			if _, ok := seasons[item.SeasonKey]; !ok {
				members, e := w.db.SeasonMembers(w.rec.ID, item.Library, item.SeasonKey)
				if e != nil {
					return false
				}
				seasons[item.SeasonKey] = seasonFingerprintFromIdentities(members, nil)
			}
			return a.MarkerSeason != "" && seasons[item.SeasonKey] == a.MarkerSeason
		})
	}
	return nil
}
