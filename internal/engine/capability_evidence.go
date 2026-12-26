package engine

import (
	"slices"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

// A diagnostic receipt belongs to one upload identity. It is never an input
// to the release decision, which still requires fresh Plex and local evidence.
func (w *ServerWorker) recordEvidence(j db.UploadJob, item db.MediaItem, cfg config.ScannerConfig, disabled []string, modes map[string]string, missing, omitted []string, chapterless, unknown bool, previous db.AnalysisProgress, inspected int64) {
	current, err := w.db.GetItem(w.rec.ID, item.Key)
	if err != nil || current == nil {
		return
	}
	p, err := w.db.AnalysisProgress(w.rec.ID, item.Key, analysisVersion(&item, []db.UploadJob{j}))
	if err != nil {
		return
	}
	all := item
	all.Missing = config.AllCapabilities
	_, wanted := evaluateItemStatus(all, cfg, nil, nil)
	if configured, ok := cfg.LibraryCapabilities[item.Library]; ok {
		wanted = configured
	}
	reports := []db.CapabilityReport{}
	for _, cap := range wanted {
		if !slices.Contains(config.AllCapabilities, cap) {
			continue
		}
		a := p.Caps[cap]
		if a.Attempts == 0 {
			a = previous.Caps[cap]
		}
		r := db.CapabilityReport{Name: cap, Checked: inspected, Attempts: a.Attempts, Requested: a.Requested, Error: a.Error, State: "verified"}
		switch {
		case unknown:
			r.State = "unknown"
		case cap == "chapters" && chapterless || cap == "intro" && item.Kind != "episode" || cap == "ads" && !item.IsDVR || cap == "sonic" && item.Kind != "track" || item.Kind == "track" && cap != "loudness" && cap != "sonic":
			r.State = "inapplicable"
		case cfg.RespectPlexLibrarySettings && !cfg.PreviewProvider.EnabledForCapability(item.Library, cap) && (slices.Contains(disabled, cap) || modes[cap] == "disabled" || modes[cap] == "recorded_only" && !item.IsDVR):
			r.State = "unsupported"
		case slices.Contains(omitted, cap) && capabilitySupportsNoMatch(cap):
			r.State = "no_match"
		case slices.Contains(omitted, cap):
			r.State = "optional"
		case slices.Contains(missing, cap):
			errText := strings.TrimSpace(a.Error)
			// Only inherit item-level LastError when this capability actually has
			// attempts/requests or LastError explicitly references this capability.
			if errText == "" && (a.Attempts > 0 || a.Requested > 0 || strings.Contains(strings.ToLower(current.LastError), strings.ToLower(cap))) {
				errText = strings.TrimSpace(current.LastError)
			}
			switch {
			case a.PublishedAt > 0 || strings.HasPrefix(errText, "awaiting_publication:"):
				r.State = "awaiting_publication"
			case strings.HasPrefix(errText, "never_started:"):
				r.State = "never_started"
			case capabilitySupportsNoMatch(cap) && strings.HasPrefix(errText, "no_match:"):
				r.State = "no_match"
			case a.Error != "" || (current.Status == "exhausted" && (a.Attempts > 0 || a.Requested > 0 || errText != "")):
				r.State = "failed"
			case a.Requested > 0:
				r.State = "awaiting"
			default:
				r.State = "missing"
			}
			if w.processingCapability(&item, cap) {
				r.State = "processing"
			}
		}
		if r.State == "verified" {
			r.Verified = inspected
		}
		if r.State == "awaiting" || r.State == "awaiting_publication" || r.State == "never_started" || r.State == "processing" || r.State == "missing" || r.State == "failed" || r.State == "unknown" {
			r.Next = current.NextRetryAt
			if current.Status == "exhausted" {
				r.Next = time.Now().Unix() + 24*3600
			}
		}
		reports = append(reports, r)
	}
	if err := w.db.SaveCapabilityReports(w.rec.ID, j, reports); err != nil {
		w.db.AddEvent(w.rec.ID, "warning", "scan", "Could not save capability diagnostics")
	}
}
