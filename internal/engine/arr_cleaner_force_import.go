package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/fabsau/sweeparr/internal/arr"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

type forceImportOutcome int

const (
	forceImportNotApplicable forceImportOutcome = iota
	forceImportDeferred
	forceImportTriggered
)

func (w *ServerWorker) isArrCleanerLiveFor(instanceName string, passDryRun bool) bool {
	if passDryRun {
		return false
	}
	curSnap := w.getCfgSnapshot()
	if curSnap.DryRun || curSnap.Arr == nil || !curSnap.Arr.Enabled || !curSnap.Arr.Cleaner.Enabled || curSnap.Arr.Cleaner.DryRun {
		return false
	}
	for _, inst := range curSnap.Arr.Instances {
		if strings.EqualFold(inst.Name, instanceName) {
			return inst.Enabled
		}
	}
	return false
}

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
	// Re-validate live server/cleaner dry-run and instance enabled state after network preflight.
	if !w.isArrCleanerLiveFor(inst.Name, false) {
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
