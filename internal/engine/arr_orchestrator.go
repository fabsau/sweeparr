package engine

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/arr"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

func (w *ServerWorker) wakeArrOrch() {
	select {
	case w.arrOrchWake <- struct{}{}:
	default:
	}
}

func (w *ServerWorker) arrClientFor(inst config.ArrInstance) (*arr.Client, error) {
	key, err := inst.ResolveAPIKey()
	if err != nil {
		return nil, err
	}
	return arr.NewClient(inst.Kind, inst.URL, key, inst.SSLVerify), nil
}

func (w *ServerWorker) recordArrInstanceStatus(inst config.ArrInstance, connected bool, version, errMsg string) {
	w.mu.Lock()
	if w.arrInstStatus == nil {
		w.arrInstStatus = map[string]ArrInstanceStatus{}
	}
	w.arrInstStatus[inst.Name] = ArrInstanceStatus{
		Name:      inst.Name,
		Kind:      inst.Kind,
		Library:   inst.Library,
		Enabled:   inst.Enabled,
		Connected: connected,
		Version:   version,
		Error:     errMsg,
	}
	if errMsg != "" {
		w.arrLastError = fmt.Sprintf("%s: %s", inst.Name, errMsg)
	}
	w.mu.Unlock()
}

func (w *ServerWorker) recordArrInstanceError(inst config.ArrInstance, err error) {
	w.recordArrInstanceStatus(inst, false, "", err.Error())
	w.db.AddEvent(w.rec.ID, "warning", "arr", fmt.Sprintf("%s error: %v", inst.Name, err))
}

func (w *ServerWorker) arrOrchestratorLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	// Brief initial settle before first sync
	select {
	case <-w.stopCh:
		return
	case <-time.After(3 * time.Second):
	case <-w.arrOrchWake:
	}

	for {
		w.runArrScheduledWork()
		select {
		case <-w.stopCh:
			return
		case <-w.arrOrchWake:
		case <-ticker.C:
		}
	}
}

func (w *ServerWorker) runArrScheduledWork() {
	w.mu.RLock()
	cfg := cloneArrConfig(w.cfg.Arr)
	paused := w.arrPaused
	demo := w.demoMode
	lastSync := w.arrLastSyncAt
	lastMissing := w.arrLastHuntMissingAt
	lastCutoff := w.arrLastHuntCutoffAt
	lastCleaner := w.arrLastCleanerAt
	quietEnabled := w.cfg.QuietHoursEnabled
	quietStart := w.cfg.QuietHoursStart
	quietEnd := w.cfg.QuietHoursEnd
	w.mu.RUnlock()

	if !cfg.Enabled || demo {
		return
	}
	now := time.Now().Unix()

	// Keep failed-import cleanup independent of the catalog sync deadline.
	if !paused && cfg.Cleaner.Enabled {
		cleanEvery := int64(cfg.Cleaner.IntervalMinutes) * 60
		if cleanEvery > 0 && (lastCleaner == 0 || now-lastCleaner >= cleanEvery) {
			ctx, cancel := context.WithTimeout(w.ctx, 2*time.Minute)
			_, _, _, _ = w.RunArrCleanerNow(ctx, "system")
			cancel()
			if w.ctx.Err() != nil {
				return
			}
		}
	}

	// 1. Periodic Sonarr/Radarr catalog + Custom Format score/cutoff import
	syncEvery := int64(cfg.SyncIntervalMinutes) * 60
	if syncEvery > 0 && (lastSync == 0 || now-lastSync >= syncEvery) {
		ctx, cancel := context.WithTimeout(w.ctx, 5*time.Minute)
		_, _ = w.SyncArrCatalogNow(ctx, "system")
		cancel()
		if w.ctx.Err() != nil {
			return
		}
	}

	if paused {
		return
	}

	// 3. Smart Periodic Search Bursts (Missing & Cutoff Unmet)
	if cfg.Hunter.Enabled {
		if cfg.Hunter.RespectQuietHours && quietEnabled && inQuietHours(quietStart, quietEnd, time.Now().Hour()) {
			return
		}
		if cfg.Hunter.MissingEnabled {
			missEvery := int64(cfg.Hunter.MissingIntervalMinutes) * 60
			if missEvery > 0 && (lastMissing == 0 || now-lastMissing >= missEvery) {
				ctx, cancel := context.WithTimeout(w.ctx, 3*time.Minute)
				_, _ = w.RunArrHuntNow(ctx, "missing", "system")
				cancel()
				if w.ctx.Err() != nil {
					return
				}
			}
		}
		if cfg.Hunter.CutoffEnabled {
			cutEvery := int64(cfg.Hunter.CutoffIntervalMinutes) * 60
			if cutEvery > 0 && (lastCutoff == 0 || now-lastCutoff >= cutEvery) {
				ctx, cancel := context.WithTimeout(w.ctx, 3*time.Minute)
				_, _ = w.RunArrHuntNow(ctx, "cutoff", "system")
				cancel()
			}
		}
	}
}

// --- Plex <-> Arr Catalog Matching ---

type plexMatchIndex struct {
	byPath     map[string]string
	byMovie    map[string]string
	byMovieLib map[string]string
	byEp       map[string]string
	byEpLib    map[string]string
}

func buildPlexMatchIndex(plexItems []db.PlexMatchItem) plexMatchIndex {
	idx := plexMatchIndex{
		byPath:     make(map[string]string, len(plexItems)),
		byMovie:    make(map[string]string, len(plexItems)),
		byMovieLib: make(map[string]string, len(plexItems)),
		byEp:       make(map[string]string, len(plexItems)),
		byEpLib:    make(map[string]string, len(plexItems)),
	}
	for _, it := range plexItems {
		for _, p := range it.FileParts {
			norm := strings.ToLower(normalizeArrPath(p.Path, nil))
			if norm != "" {
				idx.byPath[norm] = it.Key
			}
		}
		libLow := strings.ToLower(strings.TrimSpace(it.Library))
		if it.Kind == "movie" {
			t := normalizeMatchTitle(it.Title)
			if t != "" {
				idx.byMovie[t] = it.Key
				if libLow != "" {
					idx.byMovieLib[libLow+"|"+t] = it.Key
				}
			}
		} else if it.Kind == "episode" {
			show := normalizeMatchTitle(it.GrandparentTitle)
			if show != "" {
				k := fmt.Sprintf("%s|%d|%d", show, it.ParentIndex, it.ItemIndex)
				idx.byEp[k] = it.Key
				if libLow != "" {
					idx.byEpLib[libLow+"|"+k] = it.Key
				}
			}
		}
	}
	return idx
}

func normalizeMatchTitle(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func (idx plexMatchIndex) match(it db.ArrItem) string {
	if it.MappedPath != "" {
		if key, ok := idx.byPath[strings.ToLower(it.MappedPath)]; ok {
			return key
		}
	}
	if it.FilePath != "" {
		if key, ok := idx.byPath[strings.ToLower(normalizeArrPath(it.FilePath, nil))]; ok {
			return key
		}
	}
	libLow := strings.ToLower(strings.TrimSpace(it.Library))
	if it.Kind == "movie" {
		t := normalizeMatchTitle(it.Title)
		if t != "" {
			if libLow != "" {
				if key, ok := idx.byMovieLib[libLow+"|"+t]; ok {
					return key
				}
			}
			if key, ok := idx.byMovie[t]; ok {
				return key
			}
		}
	} else if it.Kind == "episode" {
		show := normalizeMatchTitle(it.GrandparentTitle)
		if show != "" {
			k := fmt.Sprintf("%s|%d|%d", show, it.ParentIndex, it.ItemIndex)
			if libLow != "" {
				if key, ok := idx.byEpLib[libLow+"|"+k]; ok {
					return key
				}
			}
			if key, ok := idx.byEp[k]; ok {
				return key
			}
		}
	}
	return ""
}

// RelinkArrCatalogToPlex re-evaluates Plex <-> Arr item links after a Plex library sync.
func (w *ServerWorker) RelinkArrCatalogToPlex() {
	arrItems, err := w.db.ListAllArrItemsForMatch(w.rec.ID)
	if err != nil || len(arrItems) == 0 {
		return
	}
	plexItems, err := w.db.ListPlexCatalogForArrMatch(w.rec.ID)
	if err != nil {
		return
	}
	idx := buildPlexMatchIndex(plexItems)
	updates := map[db.ArrItemID]string{}
	for _, it := range arrItems {
		matched := idx.match(it)
		if matched != it.PlexItemKey {
			updates[db.ArrItemID{InstanceName: it.InstanceName, Kind: it.Kind, ExternalID: it.ExternalID}] = matched
		}
	}
	if len(updates) > 0 {
		_ = w.db.UpdateArrPlexLinks(w.rec.ID, updates)
	}
}

// SyncArrCatalogNow imports movies/episodes, quality profiles, custom format scores,
// and score cutoffs from all enabled Sonarr/Radarr instances.
func (w *ServerWorker) SyncArrCatalogNow(ctx context.Context, actor string) (int, error) {
	if actor == "" {
		actor = "system"
	}
	w.mu.RLock()
	cfg := cloneArrConfig(w.cfg.Arr)
	demo := w.demoMode
	w.mu.RUnlock()

	if !cfg.Enabled {
		return 0, fmt.Errorf("Arr automation is disabled")
	}

	w.mu.Lock()
	if w.arrSyncing {
		w.mu.Unlock()
		return 0, fmt.Errorf("Arr catalog sync is already running")
	}
	w.arrSyncing = true
	w.arrLastError = ""
	w.mu.Unlock()
	w.bumpVersion(false)
	defer func() {
		w.mu.Lock()
		w.arrSyncing = false
		w.arrLastSyncAt = time.Now().Unix()
		w.mu.Unlock()
		w.bumpVersion(true)
	}()

	if demo {
		w.RelinkArrCatalogToPlex()
		counts := w.db.GetArrCounts(w.rec.ID)
		for _, inst := range cfg.Instances {
			ver := "5.14.0-demo"
			if inst.Kind == "sonarr" {
				ver = "4.0.11-demo"
			}
			w.recordArrInstanceStatus(inst, true, ver, "")
		}
		w.db.AddEventUser(w.rec.ID, "info", "arr", actor, fmt.Sprintf("Synced %d demo Arr items (Radarr/Sonarr)", counts.Total))
		return counts.Total, nil
	}

	plexItems, _ := w.db.ListPlexCatalogForArrMatch(w.rec.ID)
	plexIdx := buildPlexMatchIndex(plexItems)
	now := time.Now()
	totalSynced := 0
	var firstErr error

	for _, inst := range cfg.Instances {
		if !inst.Enabled {
			continue
		}
		mappings := inst.PathMappings
		client, err := w.arrClientFor(inst)
		if err != nil {
			w.recordArrInstanceError(inst, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		st, err := client.SystemStatus(ctx)
		if err != nil {
			w.recordArrInstanceError(inst, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		profiles, err := client.QualityProfiles(ctx)
		if err != nil {
			w.recordArrInstanceError(inst, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		profByID := make(map[int]arr.QualityProfile, len(profiles))
		for _, p := range profiles {
			profByID[p.ID] = p
		}

		// Check queue membership so we know which items are actively downloading/importing
		// (intentionally leaving importFailed searchable)
		inQueueSet := map[int64]bool{}
		if qRecs, qErr := client.Queue(ctx); qErr == nil {
			for _, qr := range qRecs {
				if !isActiveQueueStateForHunt(strings.ToLower(strings.TrimSpace(qr.TrackedDownloadState))) {
					continue
				}
				if inst.Kind == "radarr" && qr.MovieID > 0 {
					inQueueSet[qr.MovieID] = true
				} else if inst.Kind == "sonarr" && qr.EpisodeID > 0 {
					inQueueSet[qr.EpisodeID] = true
				}
			}
		}

		var imported []db.ArrItem
		if inst.Kind == "radarr" {
			movies, err := client.Movies(ctx)
			if err != nil {
				w.recordArrInstanceError(inst, err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			// Enrich Radarr movieFile metadata via batched GET /api/v3/moviefile?movieFileIds=...
			// because /api/v3/movie omits or zeroes customFormatScore on many Radarr builds.
			movieFileIDs := make([]int64, 0, len(movies))
			for _, m := range movies {
				if m.HasFile && m.MovieFile != nil && m.MovieFile.ID > 0 {
					movieFileIDs = append(movieFileIDs, m.MovieFile.ID)
				}
			}
			enrichedFiles, _ := client.MovieFilesByIDs(ctx, movieFileIDs)

			imported = make([]db.ArrItem, 0, len(movies))
			for _, m := range movies {
				prof := profByID[m.QualityProfileID]
				released, releaseAt := arr.MovieReleaseInfo(m, now)
				it := db.ArrItem{
					ServerID:          w.rec.ID,
					InstanceName:      inst.Name,
					InstanceKind:      "radarr",
					ExternalID:        m.ID,
					Kind:              "movie",
					Library:           inst.Library,
					Title:             m.Title,
					Year:              m.Year,
					Monitored:         m.Monitored,
					HasFile:           m.HasFile,
					Released:          released,
					ReleaseAt:         releaseAt,
					QualityProfile:    prof.Name,
					UpgradeAllowed:    prof.UpgradeAllowed,
					CutoffFormatScore: prof.CutoffFormatScore,
					MinFormatScore:    prof.MinFormatScore,
					SizeBytes:         m.SizeOnDisk,
					InQueue:           inQueueSet[m.ID],
				}
				if m.HasFile && m.MovieFile != nil {
					mf := *m.MovieFile
					if detailed, ok := enrichedFiles[mf.ID]; ok {
						mf.CustomFormatScore = detailed.CustomFormatScore
						if len(detailed.CustomFormats) > 0 {
							mf.CustomFormats = detailed.CustomFormats
						}
						if detailed.QualityCutoffNotMet {
							mf.QualityCutoffNotMet = true
						}
						if detailed.Quality.Quality.Name != "" {
							mf.Quality = detailed.Quality
						}
						if detailed.Path != "" {
							mf.Path = detailed.Path
						}
						if detailed.RelativePath != "" {
							mf.RelativePath = detailed.RelativePath
						}
						if detailed.Size > 0 {
							mf.Size = detailed.Size
						}
					}
					fp := mf.Path
					if fp == "" && m.Path != "" && mf.RelativePath != "" {
						fp = path.Join(strings.ReplaceAll(m.Path, "\\", "/"), strings.ReplaceAll(mf.RelativePath, "\\", "/"))
					}
					it.FilePath = fp
					it.MappedPath = normalizeArrPath(fp, mappings)
					it.QualityName = mf.Quality.Quality.Name
					it.CustomFormatScore = mf.CustomFormatScore
					it.SizeBytes = max(it.SizeBytes, mf.Size)
					cfs := make([]string, 0, len(mf.CustomFormats))
					for _, cf := range mf.CustomFormats {
						if cf.Name != "" {
							cfs = append(cfs, cf.Name)
						}
					}
					it.CustomFormats = cfs
					it.QualityCutoffMet = !mf.QualityCutoffNotMet
					it.ScoreCutoffMet = it.CustomFormatScore >= it.CutoffFormatScore
					if !prof.UpgradeAllowed {
						it.CutoffMet = true
					} else {
						it.CutoffMet = it.QualityCutoffMet && it.ScoreCutoffMet
					}
				}
				it.PlexItemKey = plexIdx.match(it)
				imported = append(imported, it)
			}
		} else {
			seriesList, err := client.Series(ctx)
			if err != nil {
				w.recordArrInstanceError(inst, err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			for _, s := range seriesList {
				if ctx.Err() != nil {
					break
				}
				prof := profByID[s.QualityProfileID]
				eps, err := client.Episodes(ctx, s.ID)
				if err != nil {
					continue
				}
				epFiles, _ := client.EpisodeFiles(ctx, s.ID)
				fileByID := make(map[int64]arr.EpisodeFile, len(epFiles))
				for _, ef := range epFiles {
					fileByID[ef.ID] = ef
				}
				for _, ep := range eps {
					if ep.SeasonNumber == 0 {
						continue // Skip specials unless explicitly needed
					}
					released, releaseAt := arr.EpisodeAirInfo(ep, now)
					it := db.ArrItem{
						ServerID:          w.rec.ID,
						InstanceName:      inst.Name,
						InstanceKind:      "sonarr",
						ExternalID:        ep.ID,
						SeriesID:          s.ID,
						Kind:              "episode",
						Library:           inst.Library,
						Title:             ep.Title,
						GrandparentTitle:  s.Title,
						ParentTitle:       fmt.Sprintf("Season %d", ep.SeasonNumber),
						ParentIndex:       ep.SeasonNumber,
						ItemIndex:         ep.EpisodeNumber,
						Year:              s.Year,
						Monitored:         s.Monitored && ep.Monitored,
						HasFile:           ep.HasFile,
						Released:          released,
						ReleaseAt:         releaseAt,
						QualityProfile:    prof.Name,
						UpgradeAllowed:    prof.UpgradeAllowed,
						CutoffFormatScore: prof.CutoffFormatScore,
						MinFormatScore:    prof.MinFormatScore,
						InQueue:           inQueueSet[ep.ID],
					}
					if ep.HasFile {
						if ef, ok := fileByID[ep.EpisodeFileID]; ok {
							fp := ef.Path
							if fp == "" && s.Path != "" && ef.RelativePath != "" {
								fp = path.Join(strings.ReplaceAll(s.Path, "\\", "/"), strings.ReplaceAll(ef.RelativePath, "\\", "/"))
							}
							it.FilePath = fp
							it.MappedPath = normalizeArrPath(fp, mappings)
							it.QualityName = ef.Quality.Quality.Name
							it.CustomFormatScore = ef.CustomFormatScore
							it.SizeBytes = ef.Size
							cfs := make([]string, 0, len(ef.CustomFormats))
							for _, cf := range ef.CustomFormats {
								if cf.Name != "" {
									cfs = append(cfs, cf.Name)
								}
							}
							it.CustomFormats = cfs
							it.QualityCutoffMet = !ef.QualityCutoffNotMet
							it.ScoreCutoffMet = it.CustomFormatScore >= it.CutoffFormatScore
							if !prof.UpgradeAllowed {
								it.CutoffMet = true
							} else {
								it.CutoffMet = it.QualityCutoffMet && it.ScoreCutoffMet
							}
						} else {
							it.QualityCutoffMet = true
							it.ScoreCutoffMet = it.CutoffFormatScore <= 0
							it.CutoffMet = !prof.UpgradeAllowed || it.ScoreCutoffMet
						}
					}
					it.PlexItemKey = plexIdx.match(it)
					imported = append(imported, it)
				}
			}
		}

		if err := w.db.ReplaceArrInstanceItems(w.rec.ID, inst.Name, imported); err != nil {
			w.recordArrInstanceError(inst, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		totalSynced += len(imported)
		w.recordArrInstanceStatus(inst, true, st.Version, "")
	}

	w.db.AddEventUser(w.rec.ID, "info", "arr", actor, fmt.Sprintf("Synced %d item(s) from configured Sonarr/Radarr instances", totalSynced))
	return totalSynced, firstErr
}

// RunArrHuntNow executes one smart round-robin burst for either "missing" or "cutoff".
func (w *ServerWorker) RunArrHuntNow(ctx context.Context, mode, actor string) (int, error) {
	if mode != "missing" && mode != "cutoff" {
		return 0, fmt.Errorf("hunt mode must be missing or cutoff")
	}
	if actor == "" {
		actor = "system"
	}
	w.mu.RLock()
	cfg := cloneArrConfig(w.cfg.Arr)
	dryRun := w.cfg.DryRun
	demo := w.demoMode
	w.mu.RUnlock()

	if !cfg.Enabled {
		return 0, fmt.Errorf("Arr automation is disabled")
	}

	w.mu.Lock()
	if w.arrHunting {
		w.mu.Unlock()
		return 0, fmt.Errorf("hunt burst is already running")
	}
	w.arrHunting = true
	w.mu.Unlock()
	w.bumpVersion(false)
	defer func() {
		now := time.Now().Unix()
		w.mu.Lock()
		w.arrHunting = false
		if mode == "missing" {
			w.arrLastHuntMissingAt = now
		} else {
			w.arrLastHuntCutoffAt = now
		}
		w.mu.Unlock()
		w.bumpVersion(true)
	}()

	burstSize := cfg.Hunter.MissingBurstCount
	actionType := "hunt_missing"
	if mode == "cutoff" {
		burstSize = cfg.Hunter.CutoffBurstCount
		actionType = "hunt_cutoff"
	}
	now := time.Now().Unix()
	cooldownBefore := now - int64(cfg.Hunter.CooldownHours)*3600
	var releaseBefore int64
	if cfg.Hunter.PostReleaseGraceHours > 0 {
		releaseBefore = now - int64(cfg.Hunter.PostReleaseGraceHours)*3600
	}
	sonarrMode := strings.ToLower(strings.TrimSpace(cfg.Hunter.SonarrSearchMode))
	if sonarrMode != "episode" && sonarrMode != "season" {
		sonarrMode = "smart"
	}
	searched := 0

	type seasonKey struct {
		seriesID int64
		season   int
	}

	for _, inst := range cfg.Instances {
		if !inst.Enabled {
			continue
		}
		var client *arr.Client
		queuedMovies := map[int64]bool{}
		queuedEpisodes := map[int64]bool{}
		queuedSeasons := map[seasonKey]bool{}
		grabbedMovies := map[int64]bool{}
		grabbedEpisodes := map[int64]bool{}
		grabbedSeasons := map[seasonKey]bool{}

		if !demo {
			var err error
			client, err = w.arrClientFor(inst)
			if err != nil {
				w.recordArrInstanceError(inst, err)
				continue
			}
			// Live queue check: count unique active downloadIds against MaxQueueItems
			// (so a 24-episode season pack counts as 1 active download) and exclude active
			// queue items (intentionally leaving importFailed searchable).
			if qRecs, qErr := client.Queue(ctx); qErr == nil {
				activeDownloads := map[string]bool{}
				for _, qr := range qRecs {
					st := strings.ToLower(strings.TrimSpace(qr.TrackedDownloadState))
					if qr.SizeLeft > 0 || st == "downloading" {
						activeDownloads[strings.ToLower(queueDownloadKey(qr))] = true
					}
					if isActiveQueueStateForHunt(st) {
						if inst.Kind == "radarr" && qr.MovieID > 0 {
							queuedMovies[qr.MovieID] = true
						} else if inst.Kind == "sonarr" {
							if qr.EpisodeID > 0 {
								queuedEpisodes[qr.EpisodeID] = true
							}
							if sn := qr.EffectiveSeasonNumber(); qr.SeriesID > 0 && sn > 0 {
								queuedSeasons[seasonKey{seriesID: qr.SeriesID, season: sn}] = true
							}
						}
					}
				}
				if cfg.Hunter.MaxQueueItems > 0 && len(activeDownloads) >= cfg.Hunter.MaxQueueItems {
					w.db.AddEventUser(w.rec.ID, "info", "arr", actor, fmt.Sprintf("%s hunt skipped: %d active download(s) at limit (%d)", inst.Name, len(activeDownloads), cfg.Hunter.MaxQueueItems))
					continue
				}
			}

			// Recent grab history deduplication: skip movies/episodes already grabbed within window.
			if cfg.Hunter.RecentGrabWindowHours > 0 {
				since := time.Unix(now, 0).UTC().Add(-time.Duration(cfg.Hunter.RecentGrabWindowHours) * time.Hour)
				if grabs, gErr := client.GrabHistorySince(ctx, since); gErr == nil {
					for _, g := range grabs {
						if inst.Kind == "radarr" && g.MovieID > 0 {
							grabbedMovies[g.MovieID] = true
						} else if inst.Kind == "sonarr" {
							if g.EpisodeID > 0 {
								grabbedEpisodes[g.EpisodeID] = true
							}
							if g.SeriesID > 0 && g.Episode != nil && g.Episode.SeasonNumber > 0 {
								grabbedSeasons[seasonKey{seriesID: g.SeriesID, season: g.Episode.SeasonNumber}] = true
							}
						}
					}
				}
			}
		}

		// Oversample candidates slightly so live queue + recent-grab filtering still fills the burst
		poolLimit := burstSize * 3
		if poolLimit < burstSize+10 {
			poolLimit = burstSize + 10
		}
		rawCands, err := w.db.PickHuntCandidates(w.rec.ID, inst.Name, mode, cfg.Hunter.MonitoredOnly, cfg.Hunter.SkipUnreleased, cooldownBefore, releaseBefore, poolLimit)
		if err != nil || len(rawCands) == 0 {
			continue
		}

		cands := make([]db.ArrItem, 0, burstSize)
		for _, it := range rawCands {
			if inst.Kind == "radarr" {
				if queuedMovies[it.ExternalID] || grabbedMovies[it.ExternalID] {
					continue
				}
			} else {
				if queuedEpisodes[it.ExternalID] || grabbedEpisodes[it.ExternalID] {
					continue
				}
			}
			cands = append(cands, it)
			if len(cands) >= burstSize {
				break
			}
		}
		if len(cands) == 0 {
			continue
		}

		// For Sonarr smart/season mode, count how many burst candidates belong to each non-special season
		seasonCounts := map[seasonKey]int{}
		if inst.Kind == "sonarr" && sonarrMode != "episode" {
			for _, it := range cands {
				if it.SeriesID > 0 && it.ParentIndex > 0 {
					seasonCounts[seasonKey{seriesID: it.SeriesID, season: it.ParentIndex}]++
				}
			}
		}
		searchedSeasons := map[seasonKey]bool{}

		for idx, it := range cands {
			if ctx.Err() != nil {
				return searched, ctx.Err()
			}
			sk := seasonKey{seriesID: it.SeriesID, season: it.ParentIndex}
			if inst.Kind == "sonarr" && searchedSeasons[sk] {
				continue // Already covered by a SeasonSearch in this burst
			}

			useSeasonSearch := false
			if inst.Kind == "sonarr" && it.SeriesID > 0 && it.ParentIndex > 0 && !queuedSeasons[sk] && !grabbedSeasons[sk] {
				if sonarrMode == "season" || (sonarrMode == "smart" && seasonCounts[sk] >= 2) {
					useSeasonSearch = true
				}
			}

			label := arrItemDisplayTitle(it)
			if useSeasonSearch {
				label = fmt.Sprintf("%s — Season %d", it.GrandparentTitle, it.ParentIndex)
			}

			if dryRun {
				if useSeasonSearch {
					searchedSeasons[sk] = true
					_ = w.db.MarkArrSeasonSearched(w.rec.ID, inst.Name, it.SeriesID, it.ParentIndex, mode, actionType, now)
				} else {
					_ = w.db.MarkArrItemSearched(w.rec.ID, inst.Name, it.Kind, it.ExternalID, actionType, now)
				}
				w.db.AddArrAction(db.ArrAction{
					ServerID: w.rec.ID, InstanceName: inst.Name, InstanceKind: inst.Kind,
					ActionType: actionType, Title: label, Library: it.Library, Status: "dry_run",
					Detail: fmt.Sprintf("[Dry-run] Would search %s (score %d/%d)", mode, it.CustomFormatScore, it.CutoffFormatScore),
					Actor:  actor,
				})
				searched++
				continue
			}

			var searchErr error
			if !demo {
				if inst.Kind == "radarr" {
					searchErr = client.SearchMovies(ctx, []int64{it.ExternalID})
				} else if useSeasonSearch {
					searchErr = client.SearchSeason(ctx, it.SeriesID, it.ParentIndex)
				} else {
					searchErr = client.SearchEpisodes(ctx, []int64{it.ExternalID})
				}
			}
			if searchErr != nil {
				w.db.AddArrAction(db.ArrAction{
					ServerID: w.rec.ID, InstanceName: inst.Name, InstanceKind: inst.Kind,
					ActionType: actionType, Title: label, Library: it.Library, Status: "failed",
					Detail: searchErr.Error(), Actor: actor,
				})
				w.db.AddEventUser(w.rec.ID, "error", "arr", actor, fmt.Sprintf("%s search failed for %s: %v", inst.Name, label, searchErr))
				continue
			}

			if useSeasonSearch {
				searchedSeasons[sk] = true
				_ = w.db.MarkArrSeasonSearched(w.rec.ID, inst.Name, it.SeriesID, it.ParentIndex, mode, actionType, now)
			} else {
				_ = w.db.MarkArrItemSearched(w.rec.ID, inst.Name, it.Kind, it.ExternalID, actionType, now)
			}
			detail := fmt.Sprintf("Triggered %s search via %s", mode, inst.Name)
			if useSeasonSearch {
				detail = fmt.Sprintf("Triggered %s SeasonSearch (%d episodes) via %s", mode, seasonCounts[sk], inst.Name)
			} else if mode == "cutoff" {
				detail = fmt.Sprintf("Triggered cutoff upgrade search via %s (score %d / %d)", inst.Name, it.CustomFormatScore, it.CutoffFormatScore)
			}
			w.db.AddArrAction(db.ArrAction{
				ServerID: w.rec.ID, InstanceName: inst.Name, InstanceKind: inst.Kind,
				ActionType: actionType, Title: label, Library: it.Library, Status: "complete",
				Detail: detail, Actor: actor,
			})
			searched++

			if !demo && cfg.Hunter.SearchDelaySeconds > 0 && idx < len(cands)-1 {
				select {
				case <-ctx.Done():
					return searched, ctx.Err()
				case <-w.stopCh:
					return searched, nil
				case <-time.After(time.Duration(cfg.Hunter.SearchDelaySeconds) * time.Second):
				}
			}
		}
	}

	if searched > 0 {
		w.db.AddEventUser(w.rec.ID, "info", "arr", actor, fmt.Sprintf("Arr %s burst searched %d item(s)", mode, searched))
	}
	return searched, nil
}

// SearchArrItems manually searches one or more selected Arr items via their Sonarr/Radarr instance.
func (w *ServerWorker) SearchArrItems(ctx context.Context, ids []db.ArrItemID, actor string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if actor == "" {
		actor = "system"
	}
	items, err := w.db.GetArrItemsByIDs(w.rec.ID, ids)
	if err != nil {
		return 0, err
	}
	if len(items) == 0 {
		return 0, nil
	}

	w.mu.RLock()
	cfg := cloneArrConfig(w.cfg.Arr)
	demo := w.demoMode
	w.mu.RUnlock()

	instByName := map[string]config.ArrInstance{}
	for _, inst := range cfg.Instances {
		instByName[strings.ToLower(inst.Name)] = inst
	}

	// Group by instance for clean batch command dispatch
	byInst := map[string][]db.ArrItem{}
	for _, it := range items {
		byInst[strings.ToLower(it.InstanceName)] = append(byInst[strings.ToLower(it.InstanceName)], it)
	}

	now := time.Now().Unix()
	searched := 0
	for key, group := range byInst {
		inst, ok := instByName[key]
		if !ok && !demo {
			continue
		}
		extIDs := make([]int64, 0, len(group))
		for _, it := range group {
			extIDs = append(extIDs, it.ExternalID)
		}
		if !demo {
			client, err := w.arrClientFor(inst)
			if err != nil {
				return searched, err
			}
			if inst.Kind == "radarr" {
				if err := client.SearchMovies(ctx, extIDs); err != nil {
					return searched, err
				}
			} else {
				if err := client.SearchEpisodes(ctx, extIDs); err != nil {
					return searched, err
				}
			}
		}
		for _, it := range group {
			_ = w.db.MarkArrItemSearched(w.rec.ID, it.InstanceName, it.Kind, it.ExternalID, "manual_search", now)
			w.db.AddArrAction(db.ArrAction{
				ServerID: w.rec.ID, InstanceName: it.InstanceName, InstanceKind: it.InstanceKind,
				ActionType: "manual_search", Title: arrItemDisplayTitle(it), Library: it.Library, Status: "complete",
				Detail: fmt.Sprintf("Manual search triggered via %s", it.InstanceName), Actor: actor,
			})
			searched++
		}
	}
	if searched > 0 {
		w.db.AddEventUser(w.rec.ID, "info", "arr", actor, fmt.Sprintf("Manual Arr search triggered for %d item(s)", searched))
		w.bumpVersion(true)
	}
	return searched, nil
}

func arrItemDisplayTitle(it db.ArrItem) string {
	if it.Kind == "episode" && it.GrandparentTitle != "" {
		return fmt.Sprintf("%s — S%02dE%02d · %s", it.GrandparentTitle, it.ParentIndex, it.ItemIndex, it.Title)
	}
	if it.Year > 0 {
		return fmt.Sprintf("%s (%d)", it.Title, it.Year)
	}
	return it.Title
}

func (w *ServerWorker) simulateArrCleanerPass(cfg config.ArrConfig, serverDryRun bool, actor string) (int, int, int, error) {
	strikes, err := w.db.ListArrQueueStrikes(w.rec.ID, "")
	if err != nil {
		return 0, 0, 0, err
	}
	dryRun := cfg.Cleaner.DryRun || serverDryRun
	now := time.Now().Unix()
	checked, struck, removed := 0, 0, 0
	for _, s := range strikes {
		checked++
		if s.Ignored {
			continue
		}
		s.LastCheckedAt = now
		shouldRemove := false
		reason := s.LastStrikeReason
		switch s.LastStrikeKind {
		case "import_failed":
			if cfg.Cleaner.ImportFailedEnabled {
				s.ImportStrikes++
				struck++
				reason = fmt.Sprintf("Import strike %d/%d: %s", s.ImportStrikes, cfg.Cleaner.ImportFailedMaxStrikes, s.StatusMessage)
				shouldRemove = s.ImportStrikes >= cfg.Cleaner.ImportFailedMaxStrikes
			}
		case "slow":
			if cfg.Cleaner.SlowEnabled {
				s.SlowStrikes++
				struck++
				reason = fmt.Sprintf("Slow strike %d/%d: %s", s.SlowStrikes, cfg.Cleaner.SlowMaxStrikes, s.LastStrikeReason)
				shouldRemove = s.SlowStrikes >= cfg.Cleaner.SlowMaxStrikes
			}
		default:
			if cfg.Cleaner.StalledEnabled {
				s.StalledStrikes++
				struck++
				reason = fmt.Sprintf("Stalled strike %d/%d: %s", s.StalledStrikes, cfg.Cleaner.StalledMaxStrikes, s.LastStrikeReason)
				shouldRemove = s.StalledStrikes >= cfg.Cleaner.StalledMaxStrikes
			}
		}
		if shouldRemove {
			if dryRun {
				_ = w.db.UpsertArrQueueStrike(s)
				w.db.AddArrAction(db.ArrAction{
					ServerID: w.rec.ID, InstanceName: s.InstanceName, InstanceKind: s.InstanceKind,
					ActionType: "cleanup_remove", Title: s.Title, Status: "dry_run",
					Detail: "[Dry-run] Would remove & redownload: " + reason, Actor: actor,
				})
			} else {
				removed++
				_ = w.db.DeleteArrQueueStrike(w.rec.ID, s.InstanceName, s.DownloadID)
				w.db.AddArrAction(db.ArrAction{
					ServerID: w.rec.ID, InstanceName: s.InstanceName, InstanceKind: s.InstanceKind,
					ActionType: "cleanup_remove", Title: s.Title, Status: "complete",
					Detail: fmt.Sprintf("Removed via %s (client=%v, blocklist=%v, redownload=%v): %s", s.InstanceName, cfg.Cleaner.RemoveFromClient, cfg.Cleaner.BlocklistRelease, cfg.Cleaner.TriggerRedownload, reason),
					Actor:  actor,
				})
			}
		} else {
			_ = w.db.UpsertArrQueueStrike(s)
			w.db.AddArrAction(db.ArrAction{
				ServerID: w.rec.ID, InstanceName: s.InstanceName, InstanceKind: s.InstanceKind,
				ActionType: "strike", Title: s.Title, Status: "warning", Detail: reason, Actor: actor,
			})
		}
	}
	return checked, struck, removed, nil
}

// isActiveQueueStateForHunt returns true for queue states that mean an item is
// actively downloading or waiting for import. "importfailed" is intentionally excluded
// so failed imports remain eligible for proactive re-search.
func isActiveQueueStateForHunt(stateLower string) bool {
	switch stateLower {
	case "", "downloading", "importing", "importpending", "importblocked":
		return true
	default:
		return false
	}
}
