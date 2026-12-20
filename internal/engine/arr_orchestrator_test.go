package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/arr"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
)

func TestArrSyncHuntAndCleaner(t *testing.T) {
	var mu sync.Mutex
	var searchedMovies []int64
	var searchedEpisodes []int64
	var deletedQueries []string

	radarrQueue := []arr.QueueRecord{
		{
			ID: 501, MovieID: 12, Title: "Bad.Import.2024.mkv", Protocol: "torrent",
			DownloadClient: "qBittorrent", DownloadID: "dl-import",
			Status: "completed", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked",
			ErrorMessage: "No files found are eligible for import", Size: 5000, SizeLeft: 0,
		},
		{
			ID: 502, MovieID: 13, Title: "Ignored.Release.mkv", Protocol: "torrent",
			DownloadClient: "qBittorrent", DownloadID: "dl-ignored",
			Status: "completed", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked",
			ErrorMessage: "Waiting for unpack", Size: 5000, SizeLeft: 0,
		},
	}

	radarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v3/system/status":
			_ = json.NewEncoder(w).Encode(arr.SystemStatus{AppName: "Radarr", Version: "5.14.0"})
		case r.URL.Path == "/api/v3/qualityprofile":
			_ = json.NewEncoder(w).Encode([]arr.QualityProfile{
				{ID: 1, Name: "UHD", UpgradeAllowed: true, CutoffFormatScore: 1500, MinFormatScore: 0},
			})
		case r.URL.Path == "/api/v3/movie":
			_ = json.NewEncoder(w).Encode([]arr.Movie{
				{
					ID: 10, Title: "Dune", Year: 2021, Monitored: true, HasFile: true, IsAvailable: true, Status: "released",
					QualityProfileID: 1,
					MovieFile: &arr.MovieFile{
						ID: 100, Path: "/data/movies/Dune/Dune.mkv", Size: 10000,
						CustomFormatScore: 1700, QualityCutoffNotMet: false,
						CustomFormats: []arr.CustomFormatRef{{ID: 1, Name: "DV"}},
					},
				},
				{
					ID: 11, Title: "Arrival", Year: 2016, Monitored: true, HasFile: true, IsAvailable: true, Status: "released",
					QualityProfileID: 1,
					MovieFile: &arr.MovieFile{
						ID: 101, Path: "/data/movies/Arrival/Arrival.mkv", Size: 8000,
						CustomFormatScore: 500, QualityCutoffNotMet: false,
					},
				},
				{
					ID: 12, Title: "Interstellar", Year: 2014, Monitored: true, HasFile: false, IsAvailable: true, Status: "released",
					QualityProfileID: 1,
				},
				{
					ID: 14, Title: "Tenet", Year: 2020, Monitored: true, HasFile: false, IsAvailable: true, Status: "released",
					QualityProfileID: 1,
				},
				{
					ID: 15, Title: "Future Film", Year: 2030, Monitored: true, HasFile: false, IsAvailable: false, Status: "announced",
					QualityProfileID: 1,
				},
			})
		case r.URL.Path == "/api/v3/queue" && r.Method == http.MethodGet:
			mu.Lock()
			recs := append([]arr.QueueRecord(nil), radarrQueue...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(arr.QueuePage{Page: 1, PageSize: 250, TotalRecords: len(recs), Records: recs})
		case r.URL.Path == "/api/v3/queue/501" && r.Method == http.MethodDelete:
			mu.Lock()
			deletedQueries = append(deletedQueries, r.URL.RawQuery)
			radarrQueue = radarrQueue[1:]
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/v3/command" && r.Method == http.MethodPost:
			var body struct {
				Name     string  `json:"name"`
				MovieIDs []int64 `json:"movieIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			searchedMovies = append(searchedMovies, body.MovieIDs...)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer radarrSrv.Close()

	sonarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v3/system/status":
			_ = json.NewEncoder(w).Encode(arr.SystemStatus{AppName: "Sonarr", Version: "4.0.11"})
		case r.URL.Path == "/api/v3/qualityprofile":
			_ = json.NewEncoder(w).Encode([]arr.QualityProfile{
				{ID: 1, Name: "HD-1080p", UpgradeAllowed: true, CutoffFormatScore: 1000},
			})
		case r.URL.Path == "/api/v3/series":
			_ = json.NewEncoder(w).Encode([]arr.Series{
				{ID: 1, Title: "Severance", Year: 2022, Monitored: true, QualityProfileID: 1, Path: "/data/tv/Severance"},
			})
		case r.URL.Path == "/api/v3/episode":
			_ = json.NewEncoder(w).Encode([]arr.Episode{
				{ID: 201, SeriesID: 1, EpisodeFileID: 301, SeasonNumber: 1, EpisodeNumber: 1, Title: "Good News", AirDateUtc: "2022-02-18T00:00:00Z", HasFile: true, Monitored: true},
				{ID: 202, SeriesID: 1, SeasonNumber: 1, EpisodeNumber: 2, Title: "Half Loop", AirDateUtc: "2022-02-18T00:00:00Z", HasFile: false, Monitored: true},
			})
		case r.URL.Path == "/api/v3/episodefile":
			_ = json.NewEncoder(w).Encode([]arr.EpisodeFile{
				{ID: 301, SeriesID: 1, SeasonNumber: 1, Path: "/data/tv/Severance/S01E01.mkv", Size: 4000, CustomFormatScore: 1200, QualityCutoffNotMet: false},
			})
		case r.URL.Path == "/api/v3/queue":
			_ = json.NewEncoder(w).Encode(arr.QueuePage{Page: 1, PageSize: 250, TotalRecords: 0, Records: []arr.QueueRecord{}})
		case r.URL.Path == "/api/v3/command" && r.Method == http.MethodPost:
			var body struct {
				EpisodeIDs []int64 `json:"episodeIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			searchedEpisodes = append(searchedEpisodes, body.EpisodeIDs...)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer sonarrSrv.Close()

	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer database.Close()

	srvRec := db.ServerRecord{
		ID: "plex", Name: "Plex", Kind: "plex", URL: "http://plex:32400",
		Config: config.DefaultScannerConfig(), Enabled: true, CreatedAt: time.Now().Unix(),
	}
	if err := database.UpsertServer(srvRec); err != nil {
		t.Fatalf("upsert server: %v", err)
	}
	if err := database.UpsertItems("plex", []db.MediaItem{
		{Key: "m1", RatingKey: "m1", Library: "Movies", Kind: "movie", Title: "Dune", Status: "complete", FileParts: []db.MediaFilePart{{Path: "/media/movies/Dune/Dune.mkv"}}},
		{Key: "m2", RatingKey: "m2", Library: "Movies", Kind: "movie", Title: "Arrival", Status: "complete", FileParts: []db.MediaFilePart{{Path: "/media/movies/Arrival/Arrival.mkv"}}},
		{Key: "e1", RatingKey: "e1", Library: "TV Shows", Kind: "episode", Title: "Good News", GrandparentTitle: "Severance", ParentIndex: 1, ItemIndex: 1, Status: "complete", FileParts: []db.MediaFilePart{{Path: "/media/tv/Severance/S01E01.mkv"}}},
	}); err != nil {
		t.Fatalf("upsert plex items: %v", err)
	}

	w := newServerWorker(database, srvRec, &mockMediaAdapter{})
	w.transferKey = [32]byte{1, 2, 3, 4}

	arrCfg := config.DefaultArrConfig()
	arrCfg.Enabled = true
	arrCfg.Hunter.Enabled = true
	arrCfg.Hunter.MissingBurstCount = 1
	arrCfg.Hunter.CutoffBurstCount = 2
	arrCfg.Hunter.SearchDelaySeconds = 0
	arrCfg.Cleaner.Enabled = true
	arrCfg.Cleaner.ImportFailedMaxStrikes = 2
	arrCfg.Cleaner.IgnorePatterns = []string{"waiting for unpack"}
	arrCfg.Instances = []config.ArrInstance{
		{
			Name: "Radarr", Kind: "radarr", URL: radarrSrv.URL, APIKey: "radarr-secret", SSLVerify: true, Enabled: true, Library: "Movies",
			PathMappings: []config.PathMapping{{Remote: "/data/movies", Local: "/media/movies"}},
		},
		{
			Name: "Sonarr", Kind: "sonarr", URL: sonarrSrv.URL, APIKey: "sonarr-secret", SSLVerify: true, Enabled: true, Library: "TV Shows",
			PathMappings: []config.PathMapping{{Remote: "/data/tv", Local: "/media/tv"}},
		},
	}
	if err := w.SetArrSettings(arrCfg); err != nil {
		t.Fatalf("SetArrSettings: %v", err)
	}

	// Verify API key redaction + preservation on subsequent save without key
	redacted := w.ArrSettings()
	if redacted.Instances[0].APIKey != "" || !redacted.Instances[0].HasAPIKey {
		t.Fatalf("expected API key redacted with HasAPIKey=true, got %+v", redacted.Instances[0])
	}
	if err := w.SetArrSettings(redacted); err != nil {
		t.Fatalf("expected saved API key preserved when omitted on update: %v", err)
	}

	ctx := context.Background()
	synced, err := w.SyncArrCatalogNow(ctx, "admin")
	if err != nil {
		t.Fatalf("SyncArrCatalogNow: %v", err)
	}
	if synced != 7 {
		t.Fatalf("expected 7 synced items (5 movies + 2 episodes), got %d", synced)
	}

	// Verify Overview Plex items have Arr scores & cutoffs attached
	itemsPage, err := database.QueryItems(db.ItemQuery{ServerID: "plex", Sort: "score_desc"})
	if err != nil {
		t.Fatalf("QueryItems: %v", err)
	}
	if len(itemsPage.Items) != 3 {
		t.Fatalf("expected 3 plex items, got %d", len(itemsPage.Items))
	}
	if itemsPage.Items[0].Title != "Dune" || itemsPage.Items[0].Arr == nil || itemsPage.Items[0].Arr.CustomFormatScore != 1700 || !itemsPage.Items[0].Arr.CutoffMet {
		t.Fatalf("expected Dune first with score 1700/1500 met, got %+v", itemsPage.Items[0])
	}
	if itemsPage.Items[2].Title != "Arrival" || itemsPage.Items[2].Arr == nil || itemsPage.Items[2].Arr.CustomFormatScore != 500 || itemsPage.Items[2].Arr.CutoffMet {
		t.Fatalf("expected Arrival last with score 500/1500 unmet, got %+v", itemsPage.Items[2])
	}

	// Verify Missing Hunt burst (Interstellar is in queue so Tenet should be picked for Radarr, and ep 202 for Sonarr; Future Film skipped!)
	n, err := w.RunArrHuntNow(ctx, "missing", "admin")
	if err != nil {
		t.Fatalf("RunArrHuntNow missing: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 missing searches (Tenet + Half Loop), got %d", n)
	}
	if len(searchedMovies) != 1 || searchedMovies[0] != 14 {
		t.Fatalf("expected Radarr search for movie 14 (Tenet), got %v", searchedMovies)
	}
	if len(searchedEpisodes) != 1 || searchedEpisodes[0] != 202 {
		t.Fatalf("expected Sonarr search for ep 202, got %v", searchedEpisodes)
	}

	// Verify Cutoff Unmet Hunt burst picks Arrival (movie 11)
	n, err = w.RunArrHuntNow(ctx, "cutoff", "admin")
	if err != nil {
		t.Fatalf("RunArrHuntNow cutoff: %v", err)
	}
	if n != 1 || len(searchedMovies) != 2 || searchedMovies[1] != 11 {
		t.Fatalf("expected cutoff search for movie 11 (Arrival), got count=%d movies=%v", n, searchedMovies)
	}

	// Verify 2-strike import failure removal via Radarr & ignore pattern skip
	checked, struck, removed, err := w.RunArrCleanerNow(ctx, "system")
	if err != nil {
		t.Fatalf("cleaner pass 1: %v", err)
	}
	if checked != 2 || struck != 1 || removed != 0 {
		t.Fatalf("pass 1: expected checked=2 struck=1 removed=0, got %d/%d/%d", checked, struck, removed)
	}
	checked, struck, removed, err = w.RunArrCleanerNow(ctx, "system")
	if err != nil {
		t.Fatalf("cleaner pass 2: %v", err)
	}
	if checked != 2 || struck != 1 || removed != 1 {
		t.Fatalf("pass 2: expected checked=2 struck=1 removed=1, got %d/%d/%d", checked, struck, removed)
	}
	if len(deletedQueries) != 1 || deletedQueries[0] != "blocklist=true&changeCategory=false&removeFromClient=true&skipRedownload=false" {
		t.Fatalf("unexpected Radarr queue delete call: %v", deletedQueries)
	}
}

func TestEvaluateQueueRecordStalledAndSlow(t *testing.T) {
	inst := config.ArrInstance{Name: "Radarr", Kind: "radarr"}
	cleaner := config.DefaultArrConfig().Cleaner
	cleaner.StalledMaxStrikes = 2
	cleaner.SlowMaxStrikes = 2
	cleaner.SlowMinSpeedKiBps = 500
	cleaner.ResetStrikesOnProgress = true

	rec := arr.QueueRecord{
		ID: 1, DownloadID: "dl-1", Title: "Slow.Movie.mkv", Status: "downloading",
		TrackedDownloadState: "downloading", TrackedDownloadStatus: "ok",
		Size: 100_000_000, SizeLeft: 90_000_000, TimeLeft: "05:00:00",
	}

	// First observation: baseline, no strike yet
	s1, struck, remove, _ := evaluateQueueRecord("srv", inst, cleaner, rec, nil, 1000)
	if struck || remove {
		t.Fatalf("expected no strike on first observation, got struck=%v remove=%v", struck, remove)
	}

	// Second observation 60s later with 0 progress -> stalled strike 1/2
	s2, struck, remove, _ := evaluateQueueRecord("srv", inst, cleaner, rec, &s1, 1060)
	if !struck || remove || s2.StalledStrikes != 1 {
		t.Fatalf("expected stalled strike 1/2, got struck=%v remove=%v strikes=%d", struck, remove, s2.StalledStrikes)
	}

	// Third observation 60s later with slow progress (600 KiB in 60s = 10 KiB/s < 500 KiB/s) -> resets stalled, issues slow strike 1/2
	rec.SizeLeft = 90_000_000 - 600*1024
	s3, struck, remove, _ := evaluateQueueRecord("srv", inst, cleaner, rec, &s2, 1120)
	if !struck || remove || s3.StalledStrikes != 0 || s3.SlowStrikes != 1 {
		t.Fatalf("expected stalled reset & slow strike 1/2, got stalled=%d slow=%d remove=%v", s3.StalledStrikes, s3.SlowStrikes, remove)
	}

	// Fourth observation 60s later still slow -> slow strike 2/2 -> shouldRemove=true
	rec.SizeLeft -= 600 * 1024
	s4, struck, remove, _ := evaluateQueueRecord("srv", inst, cleaner, rec, &s3, 1180)
	if !struck || !remove || s4.SlowStrikes != 2 {
		t.Fatalf("expected slow strike 2/2 and removal, got slow=%d remove=%v", s4.SlowStrikes, remove)
	}
}

func TestArrHunterRoundRobinCooldownQueueCapAndDryRun(t *testing.T) {
	var mu sync.Mutex
	var searched []int64
	queueCount := 0

	radarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v3/system/status":
			_ = json.NewEncoder(w).Encode(arr.SystemStatus{AppName: "Radarr", Version: "5.14.0"})
		case r.URL.Path == "/api/v3/qualityprofile":
			_ = json.NewEncoder(w).Encode([]arr.QualityProfile{{ID: 1, Name: "HD", UpgradeAllowed: true, CutoffFormatScore: 1000}})
		case r.URL.Path == "/api/v3/movie":
			_ = json.NewEncoder(w).Encode([]arr.Movie{
				{ID: 1, Title: "Film A", Year: 2024, Monitored: true, HasFile: false, IsAvailable: true, Status: "released", QualityProfileID: 1},
				{ID: 2, Title: "Film B", Year: 2023, Monitored: true, HasFile: false, IsAvailable: true, Status: "released", QualityProfileID: 1},
				{ID: 3, Title: "Film C", Year: 2022, Monitored: true, HasFile: false, IsAvailable: true, Status: "released", QualityProfileID: 1},
				{ID: 4, Title: "Film D", Year: 2021, Monitored: true, HasFile: false, IsAvailable: true, Status: "released", QualityProfileID: 1},
				{ID: 5, Title: "Unmonitored Film", Year: 2020, Monitored: false, HasFile: false, IsAvailable: true, Status: "released", QualityProfileID: 1},
			})
		case r.URL.Path == "/api/v3/queue":
			mu.Lock()
			n := queueCount
			mu.Unlock()
			recs := make([]arr.QueueRecord, n)
			for i := range recs {
				recs[i] = arr.QueueRecord{ID: int64(900 + i), DownloadID: fmt.Sprintf("dl-%d", i), SizeLeft: 100, TrackedDownloadState: "downloading"}
			}
			_ = json.NewEncoder(w).Encode(arr.QueuePage{Page: 1, PageSize: 250, TotalRecords: n, Records: recs})
		case r.URL.Path == "/api/v3/command":
			var body struct {
				MovieIDs []int64 `json:"movieIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			searched = append(searched, body.MovieIDs...)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer radarrSrv.Close()

	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	srvRec := db.ServerRecord{ID: "plex", Name: "Plex", Kind: "plex", URL: "http://plex:32400", Config: config.DefaultScannerConfig(), Enabled: true, CreatedAt: time.Now().Unix()}
	if err := database.UpsertServer(srvRec); err != nil {
		t.Fatal(err)
	}
	w := newServerWorker(database, srvRec, &mockMediaAdapter{})
	w.transferKey = [32]byte{9, 8, 7, 6}

	arrCfg := config.DefaultArrConfig()
	arrCfg.Enabled = true
	arrCfg.Hunter.Enabled = true
	arrCfg.Hunter.MissingBurstCount = 2
	arrCfg.Hunter.CooldownHours = 24
	arrCfg.Hunter.MaxQueueItems = 2
	arrCfg.Hunter.SearchDelaySeconds = 0
	arrCfg.Instances = []config.ArrInstance{
		{Name: "Radarr", Kind: "radarr", URL: radarrSrv.URL, APIKey: "key", SSLVerify: true, Enabled: true, Library: "Movies"},
	}
	if err := w.SetArrSettings(arrCfg); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if _, err := w.SyncArrCatalogNow(ctx, "admin"); err != nil {
		t.Fatal(err)
	}

	// Burst 1 picks first 2 monitored missing movies (1, 2)
	n, err := w.RunArrHuntNow(ctx, "missing", "system")
	if err != nil || n != 2 {
		t.Fatalf("burst 1: expected 2, got %d err=%v", n, err)
	}
	// Burst 2 picks next 2 monitored missing movies (3, 4) — proving round-robin!
	n, err = w.RunArrHuntNow(ctx, "missing", "system")
	if err != nil || n != 2 {
		t.Fatalf("burst 2: expected 2, got %d err=%v", n, err)
	}
	// Burst 3 finds 0 because all 4 monitored items are within 24h cooldown (and item 5 is unmonitored)
	n, err = w.RunArrHuntNow(ctx, "missing", "system")
	if err != nil || n != 0 {
		t.Fatalf("burst 3: expected 0 in cooldown, got %d err=%v", n, err)
	}
	if len(searched) != 4 || searched[0] != 1 || searched[1] != 2 || searched[2] != 3 || searched[3] != 4 {
		t.Fatalf("expected round-robin order [1 2 3 4], got %v", searched)
	}

	// Queue cap prevents burst when queue >= MaxQueueItems
	mu.Lock()
	queueCount = 3
	mu.Unlock()
	_ = database.MarkArrItemSearched("plex", "Radarr", "movie", 1, "reset", 0)
	n, err = w.RunArrHuntNow(ctx, "missing", "system")
	if err != nil || n != 0 {
		t.Fatalf("expected queue cap to skip burst, got %d err=%v", n, err)
	}

	// Dry-run records dry_run action without calling Radarr command API
	mu.Lock()
	queueCount = 0
	mu.Unlock()
	w.mu.Lock()
	w.cfg.DryRun = true
	w.mu.Unlock()
	n, err = w.RunArrHuntNow(ctx, "missing", "system")
	if err != nil || n != 1 || len(searched) != 4 {
		t.Fatalf("expected dry-run to count 1 without HTTP search call, got n=%d searched=%v err=%v", n, searched, err)
	}
}

func TestArrCleanerHealthyImportPendingNotStruckAndDryRun(t *testing.T) {
	inst := config.ArrInstance{Name: "Sonarr", Kind: "sonarr"}
	cleaner := config.DefaultArrConfig().Cleaner
	cleaner.ImportFailedMaxStrikes = 1

	// Normal healthy importPending (trackedDownloadStatus=ok, no messages) must NOT be struck
	healthyRec := arr.QueueRecord{
		ID: 10, DownloadID: "dl-ok", Title: "Good.Episode.mkv", Status: "completed",
		TrackedDownloadStatus: "ok", TrackedDownloadState: "importPending", Size: 1000, SizeLeft: 0,
	}
	_, struck, remove, _ := evaluateQueueRecord("srv", inst, cleaner, healthyRec, nil, 1000)
	if struck || remove {
		t.Fatalf("healthy importPending should not be struck, got struck=%v remove=%v", struck, remove)
	}

	// Warning importPending WITH message MUST be struck
	warnRec := healthyRec
	warnRec.TrackedDownloadStatus = "warning"
	warnRec.ErrorMessage = "Manual import required"
	s, struck, remove, _ := evaluateQueueRecord("srv", inst, cleaner, warnRec, nil, 1000)
	if !struck || !remove || s.ImportStrikes != 1 {
		t.Fatalf("warning importPending should be struck & removed, got struck=%v remove=%v strikes=%d", struck, remove, s.ImportStrikes)
	}

	// Slow ETA exceeding SlowMaxETAMinutes triggers slow strike even if speed is above min
	cleaner.SlowMinSpeedKiBps = 1
	cleaner.SlowMaxETAMinutes = 60
	slowETARec := arr.QueueRecord{
		ID: 11, DownloadID: "dl-eta", Title: "Huge.Remux.mkv", Status: "downloading",
		TrackedDownloadStatus: "ok", TrackedDownloadState: "downloading",
		Size: 100_000_000, SizeLeft: 90_000_000, TimeLeft: "03:00:00",
	}
	prev := db.ArrQueueStrike{SizeLeftBytes: 91_000_000, LastCheckedAt: 1000}
	s2, struck, _, _ := evaluateQueueRecord("srv", inst, cleaner, slowETARec, &prev, 1060)
	if !struck || s2.SlowStrikes != 1 {
		t.Fatalf("expected ETA > 60m to issue slow strike, got struck=%v slow=%d", struck, s2.SlowStrikes)
	}
}

func TestArrCleanerSeasonPackGroupingAndEdgeCases(t *testing.T) {
	// 1. Unit edge cases on evaluateQueueRecord
	inst := config.ArrInstance{Name: "Sonarr", Kind: "sonarr"}
	cleaner := config.DefaultArrConfig().Cleaner
	cleaner.ImportFailedMaxStrikes = 2

	// Empty statusMessages & errorMessage on importBlocked must NOT strike (transient state)
	emptyBlocked := arr.QueueRecord{
		ID: 1, SeriesID: 1, EpisodeID: 10, DownloadID: "dl-empty", Title: "Transient.mkv",
		TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked",
	}
	if _, struck, _, _ := evaluateQueueRecord("srv", inst, cleaner, emptyBlocked, nil, 1000); struck {
		t.Fatal("expected importBlocked with empty statusMessages to NOT be struck")
	}

	// Downloading state WITH "Unable to import automatically" MUST be struck as import_failed
	dlAutoFail := arr.QueueRecord{
		ID: 2, SeriesID: 1, EpisodeID: 11, DownloadID: "dl-auto", Title: "EdgeCase.mkv",
		Status: "downloading", TrackedDownloadStatus: "warning", TrackedDownloadState: "downloading",
		StatusMessages: []arr.QueueStatusMessage{{Title: "EdgeCase.mkv", Messages: []string{"Unable to import automatically: Invalid video file"}}},
	}
	sAuto, struck, _, _ := evaluateQueueRecord("srv", inst, cleaner, dlAutoFail, nil, 1000)
	if !struck || sAuto.ImportStrikes != 1 || sAuto.LastStrikeKind != "import_failed" {
		t.Fatalf("expected downloading + 'Unable to import automatically' to get import strike, got struck=%v state=%+v", struck, sAuto)
	}

	// Include pattern mode: ONLY strike when message matches configured pattern
	incCleaner := cleaner
	incCleaner.ImportPatternMode = "include"
	incCleaner.IgnorePatterns = []string{"corrupt archive"}
	if _, struck, _, _ := evaluateQueueRecord("srv", inst, incCleaner, dlAutoFail, nil, 1000); struck {
		t.Fatal("include mode should NOT strike non-matching message")
	}
	dlCorrupt := dlAutoFail
	dlCorrupt.StatusMessages = []arr.QueueStatusMessage{{Title: "x", Messages: []string{"Corrupt archive detected"}}}
	if _, struck, _, _ := evaluateQueueRecord("srv", inst, incCleaner, dlCorrupt, nil, 1000); !struck {
		t.Fatal("include mode SHOULD strike matching message")
	}

	// 2. Full cleaner pass: 5-episode season pack shares one downloadId -> 1 strike per pass (NOT 5!),
	// torrent changeCategory=true (removeFromClient=false), usenet changeCategory=false (removeFromClient=true),
	// unmatched download skipped when process_no_content_id=false, and recurring download loop guard!
	var mu sync.Mutex
	deleted := map[int64][]string{}
	queue := []arr.QueueRecord{
		// 5 episodes of a season pack sharing downloadId "pack-s01" (torrent)
		{ID: 101, SeriesID: 7, EpisodeID: 701, DownloadID: "pack-s01", Title: "Show.S01.Pack", Protocol: "torrent", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked", ErrorMessage: "No eligible video files"},
		{ID: 102, SeriesID: 7, EpisodeID: 702, DownloadID: "pack-s01", Title: "Show.S01.Pack", Protocol: "torrent", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked", ErrorMessage: "No eligible video files"},
		{ID: 103, SeriesID: 7, EpisodeID: 703, DownloadID: "pack-s01", Title: "Show.S01.Pack", Protocol: "torrent", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked", ErrorMessage: "No eligible video files"},
		{ID: 104, SeriesID: 7, EpisodeID: 704, DownloadID: "pack-s01", Title: "Show.S01.Pack", Protocol: "torrent", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked", ErrorMessage: "No eligible video files"},
		{ID: 105, SeriesID: 7, EpisodeID: 705, DownloadID: "pack-s01", Title: "Show.S01.Pack", Protocol: "torrent", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked", ErrorMessage: "No eligible video files"},
		// Usenet download (changeCategory must NOT apply to usenet!)
		{ID: 201, SeriesID: 8, EpisodeID: 801, DownloadID: "nzb-bad", Title: "Usenet.Show.S01E01", Protocol: "usenet", TrackedDownloadStatus: "warning", TrackedDownloadState: "importFailed", ErrorMessage: "Unpack failed"},
		// Unmatched download with NO content ID (skipped when ProcessNoContentID=false)
		{ID: 301, SeriesID: 0, EpisodeID: 0, DownloadID: "orphan-dl", Title: "Unknown.Release", Protocol: "torrent", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked", ErrorMessage: "Unknown series"},
	}

	sonarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v3/queue" && r.Method == http.MethodGet:
			mu.Lock()
			recs := append([]arr.QueueRecord(nil), queue...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(arr.QueuePage{Page: 1, PageSize: 250, TotalRecords: len(recs), Records: recs})
		case strings.HasPrefix(r.URL.Path, "/api/v3/queue/") && r.Method == http.MethodDelete:
			var id int64
			_, _ = fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/api/v3/queue/"), "%d", &id)
			mu.Lock()
			deleted[id] = append(deleted[id], r.URL.RawQuery)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer sonarrSrv.Close()

	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	srvRec := db.ServerRecord{ID: "plex", Name: "Plex", Kind: "plex", URL: "http://plex:32400", Config: config.DefaultScannerConfig(), Enabled: true, CreatedAt: time.Now().Unix()}
	_ = database.UpsertServer(srvRec)
	w := newServerWorker(database, srvRec, &mockMediaAdapter{})
	w.transferKey = [32]byte{5, 5, 5, 5}

	arrCfg := config.DefaultArrConfig()
	arrCfg.Enabled = true
	arrCfg.Cleaner.Enabled = true
	arrCfg.Cleaner.ImportFailedMaxStrikes = 2
	arrCfg.Cleaner.ProcessNoContentID = false
	arrCfg.Cleaner.ChangeCategory = true
	arrCfg.Cleaner.RemoveFromClient = true
	arrCfg.Cleaner.BlocklistRelease = true
	arrCfg.Cleaner.TriggerRedownload = true
	arrCfg.Instances = []config.ArrInstance{
		{Name: "Sonarr", Kind: "sonarr", URL: sonarrSrv.URL, APIKey: "k", SSLVerify: true, Enabled: true, Library: "TV"},
	}
	if err := w.SetArrSettings(arrCfg); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	// Pass 1: season pack (5 rows) + usenet = 2 checked, 2 struck (1 each!), 0 removed, orphan skipped!
	checked, struckN, removed, err := w.RunArrCleanerNow(ctx, "system")
	if err != nil || checked != 2 || struckN != 2 || removed != 0 {
		t.Fatalf("pass 1: want checked=2 struck=2 removed=0, got %d/%d/%d err=%v", checked, struckN, removed, err)
	}
	st, _ := database.GetArrQueueStrike("plex", "Sonarr", "pack-s01")
	if st == nil || st.ImportStrikes != 1 {
		t.Fatalf("expected season pack to have exactly 1 strike after pass 1, got %+v", st)
	}

	// Pass 2: hits max strikes=2 -> removes both!
	// Torrent pack-s01 must get changeCategory=true&removeFromClient=false&skipRedownload=false
	// Usenet nzb-bad must get changeCategory=false&removeFromClient=true&skipRedownload=false
	checked, struckN, removed, err = w.RunArrCleanerNow(ctx, "system")
	if err != nil || checked != 2 || struckN != 2 || removed != 2 {
		t.Fatalf("pass 2: want checked=2 struck=2 removed=2, got %d/%d/%d err=%v", checked, struckN, removed, err)
	}
	if got := deleted[101]; len(got) != 1 || got[0] != "blocklist=true&changeCategory=true&removeFromClient=false&skipRedownload=false" {
		t.Fatalf("unexpected torrent season-pack delete query: %v", got)
	}
	if got := deleted[201]; len(got) != 1 || got[0] != "blocklist=true&changeCategory=false&removeFromClient=true&skipRedownload=false" {
		t.Fatalf("unexpected usenet delete query: %v", got)
	}
	if len(deleted[301]) != 0 {
		t.Fatalf("orphan download should not have been deleted: %v", deleted[301])
	}

	// Pass 3 & 4: pack-s01 returns again (same downloadId!) -> recurring loop guard forces skipRedownload=true!
	_, _, _, _ = w.RunArrCleanerNow(ctx, "system")
	_, _, _, _ = w.RunArrCleanerNow(ctx, "system")
	if got := deleted[101]; len(got) != 2 || got[1] != "blocklist=true&changeCategory=true&removeFromClient=false&skipRedownload=true" {
		t.Fatalf("expected recurring downloadId to force skipRedownload=true, got %v", got)
	}

	// Enable ProcessNoContentID -> orphan download gets removed with skipRedownload=true!
	arrCfg.Cleaner.ProcessNoContentID = true
	arrCfg.Cleaner.ImportFailedMaxStrikes = 1
	_ = w.SetArrSettings(arrCfg)
	mu.Lock()
	queue = []arr.QueueRecord{
		{ID: 301, SeriesID: 0, EpisodeID: 0, DownloadID: "orphan-dl", Title: "Unknown.Release", Protocol: "torrent", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked", ErrorMessage: "Unknown series"},
	}
	mu.Unlock()
	checked, struckN, removed, err = w.RunArrCleanerNow(ctx, "system")
	if err != nil || checked != 1 || struckN != 1 || removed != 1 {
		t.Fatalf("orphan pass: want 1/1/1, got %d/%d/%d err=%v", checked, struckN, removed, err)
	}
	if got := deleted[301]; len(got) != 1 || !strings.Contains(got[0], "skipRedownload=true") {
		t.Fatalf("expected unmatched download to force skipRedownload=true, got %v", got)
	}
}

func TestArrCleanerSafeForceImport(t *testing.T) {
	var mu sync.Mutex
	cmdInFlight := true
	manualImportCalls := 0
	var importedPaths []string

	sonarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/queue":
			_ = json.NewEncoder(w).Encode(arr.QueuePage{
				Page: 1, PageSize: 250, TotalRecords: 2,
				Records: []arr.QueueRecord{
					{
						ID: 10, SeriesID: 7, EpisodeID: 701, DownloadID: "dl-safe", Title: "Show.S01E01.mkv",
						Protocol: "torrent", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked",
						StatusMessages: []arr.QueueStatusMessage{
							{Title: "Show.S01E01.mkv", Messages: []string{"Found matching series via grab history, but release was matched to series by ID. Automatic import is not possible."}},
						},
					},
					{
						ID: 11, SeriesID: 7, EpisodeID: 702, DownloadID: "dl-unsafe", Title: "Show.S01E02.mkv",
						Protocol: "torrent", TrackedDownloadStatus: "warning", TrackedDownloadState: "importBlocked",
						StatusMessages: []arr.QueueStatusMessage{
							{Title: "Show.S01E02.mkv", Messages: []string{"Not an upgrade for existing episode file"}},
						},
					},
				},
			})
		case "/api/v3/command":
			if r.Method == http.MethodGet {
				mu.Lock()
				busy := cmdInFlight
				mu.Unlock()
				if busy {
					_ = json.NewEncoder(w).Encode([]arr.CommandStatus{{ID: 1, Name: "DownloadedEpisodesScan", Status: "started"}})
				} else {
					_ = json.NewEncoder(w).Encode([]arr.CommandStatus{{ID: 1, Name: "DownloadedEpisodesScan", Status: "completed"}})
				}
				return
			}
			var body struct {
				Name  string                 `json:"name"`
				Files []arr.ManualImportFile `json:"files"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			if body.Name == "ManualImport" {
				manualImportCalls++
				for _, f := range body.Files {
					importedPaths = append(importedPaths, f.Path)
				}
			}
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case "/api/v3/manualimport":
			_ = json.NewEncoder(w).Encode([]arr.ManualImportCandidate{
				{
					Path: "/dl/Show.S01E01.mkv", DownloadID: "dl-safe",
					Series:     &arr.ManualImportRef{ID: 7},
					Episodes:   []arr.ManualImportRef{{ID: 701}},
					Rejections: []arr.ManualImportRejection{{Reason: "Release was matched to series by ID"}},
				},
				{
					Path: "/dl/sample.mkv", DownloadID: "dl-safe",
					Series:     &arr.ManualImportRef{ID: 7},
					Episodes:   []arr.ManualImportRef{{ID: 701}},
					Rejections: []arr.ManualImportRejection{{Reason: "Sample"}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer sonarrSrv.Close()

	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	srvRec := db.ServerRecord{ID: "plex", Name: "Plex", Kind: "plex", URL: "http://plex:32400", Config: config.DefaultScannerConfig(), Enabled: true, CreatedAt: time.Now().Unix()}
	_ = database.UpsertServer(srvRec)
	w := newServerWorker(database, srvRec, &mockMediaAdapter{})
	w.transferKey = [32]byte{6, 6, 6, 6}

	arrCfg := config.DefaultArrConfig()
	arrCfg.Enabled = true
	arrCfg.Cleaner.Enabled = true
	arrCfg.Cleaner.AutoForceImport = true
	arrCfg.Cleaner.ImportFailedMaxStrikes = 3
	arrCfg.Instances = []config.ArrInstance{
		{Name: "Sonarr", Kind: "sonarr", URL: sonarrSrv.URL, APIKey: "k", SSLVerify: true, Enabled: true, Library: "TV"},
	}
	_ = w.SetArrSettings(arrCfg)

	ctx := context.Background()
	// Pass 1: DownloadedEpisodesScan is in-flight -> dl-safe defers WITHOUT strike; dl-unsafe gets struck!
	_, struck, _, err := w.RunArrCleanerNow(ctx, "system")
	if err != nil || struck != 1 || manualImportCalls != 0 {
		t.Fatalf("pass 1 (in-flight): want struck=1 manualImport=0, got struck=%d manualImport=%d err=%v", struck, manualImportCalls, err)
	}

	// Pass 2: Sonarr idle -> dl-safe triggers ManualImport with ONLY /dl/Show.S01E01.mkv (skipping sample.mkv)!
	mu.Lock()
	cmdInFlight = false
	mu.Unlock()
	_, struck, _, err = w.RunArrCleanerNow(ctx, "system")
	if err != nil || struck != 1 || manualImportCalls != 1 {
		t.Fatalf("pass 2 (idle): want struck=1 manualImport=1, got struck=%d manualImport=%d err=%v", struck, manualImportCalls, err)
	}
	if len(importedPaths) != 1 || importedPaths[0] != "/dl/Show.S01E01.mkv" {
		t.Fatalf("expected only non-sample file imported, got %v", importedPaths)
	}
	actions, _ := database.QueryArrActions(db.ArrActionQuery{ServerID: "plex", ActionType: "force_import"})
	if actions.Total != 1 {
		t.Fatalf("expected 1 force_import action recorded, got %d", actions.Total)
	}
}

func TestArrRadarrMovieFileScoreEnrichmentAndSmartSeeker(t *testing.T) {
	var mu sync.Mutex
	var radarrSearched []int64
	var sonarrCommands []map[string]any
	now := time.Now().UTC()

	radarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/system/status":
			_ = json.NewEncoder(w).Encode(arr.SystemStatus{AppName: "Radarr", Version: "5.14.0"})
		case "/api/v3/qualityprofile":
			_ = json.NewEncoder(w).Encode([]arr.QualityProfile{{ID: 1, Name: "UHD", UpgradeAllowed: true, CutoffFormatScore: 1500}})
		case "/api/v3/movie":
			// Simulate Radarr returning CustomFormatScore: 0 on /movie while /moviefile holds the real score 1900!
			_ = json.NewEncoder(w).Encode([]arr.Movie{
				{
					ID: 1, Title: "Score Enriched", Year: 2024, Monitored: true, HasFile: true, IsAvailable: true, Status: "released",
					QualityProfileID: 1,
					MovieFile:        &arr.MovieFile{ID: 501, Path: "/movies/Enriched.mkv", CustomFormatScore: 0},
				},
				{
					ID: 2, Title: "Recently Grabbed", Year: 2024, Monitored: true, HasFile: false, IsAvailable: true, Status: "released",
					DigitalRelease: now.Add(-48 * time.Hour).Format(time.RFC3339), QualityProfileID: 1,
				},
				{
					ID: 3, Title: "Inside Grace Window", Year: 2026, Monitored: true, HasFile: false, IsAvailable: true, Status: "released",
					DigitalRelease: now.Add(-1 * time.Hour).Format(time.RFC3339), QualityProfileID: 1,
				},
				{
					ID: 4, Title: "Eligible Movie", Year: 2023, Monitored: true, HasFile: false, IsAvailable: true, Status: "released",
					DigitalRelease: now.Add(-72 * time.Hour).Format(time.RFC3339), QualityProfileID: 1,
				},
			})
		case "/api/v3/moviefile":
			_ = json.NewEncoder(w).Encode([]arr.MovieFile{
				{ID: 501, Path: "/movies/Enriched.mkv", CustomFormatScore: 1900, CustomFormats: []arr.CustomFormatRef{{ID: 1, Name: "TrueHD"}}},
			})
		case "/api/v3/queue":
			_ = json.NewEncoder(w).Encode(arr.QueuePage{Page: 1, PageSize: 250, TotalRecords: 0, Records: []arr.QueueRecord{}})
		case "/api/v3/history/since":
			// Movie 2 was grabbed 2 hours ago -> must be skipped by recent grab dedup!
			_ = json.NewEncoder(w).Encode([]arr.HistoryRecord{{ID: 99, MovieID: 2, EventType: "grabbed"}})
		case "/api/v3/command":
			var body struct {
				MovieIDs []int64 `json:"movieIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			radarrSearched = append(radarrSearched, body.MovieIDs...)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer radarrSrv.Close()

	sonarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/system/status":
			_ = json.NewEncoder(w).Encode(arr.SystemStatus{AppName: "Sonarr", Version: "4.0.11"})
		case "/api/v3/qualityprofile":
			_ = json.NewEncoder(w).Encode([]arr.QualityProfile{{ID: 1, Name: "HD", UpgradeAllowed: true, CutoffFormatScore: 1000}})
		case "/api/v3/series":
			_ = json.NewEncoder(w).Encode([]arr.Series{{ID: 7, Title: "Andor", Year: 2022, Monitored: true, QualityProfileID: 1}})
		case "/api/v3/episode":
			aired := now.Add(-48 * time.Hour).Format(time.RFC3339)
			_ = json.NewEncoder(w).Encode([]arr.Episode{
				{ID: 701, SeriesID: 7, SeasonNumber: 1, EpisodeNumber: 1, Title: "Ep 1", AirDateUtc: aired, HasFile: false, Monitored: true},
				{ID: 702, SeriesID: 7, SeasonNumber: 1, EpisodeNumber: 2, Title: "Ep 2", AirDateUtc: aired, HasFile: false, Monitored: true},
				{ID: 703, SeriesID: 7, SeasonNumber: 2, EpisodeNumber: 1, Title: "S2 Ep 1", AirDateUtc: aired, HasFile: false, Monitored: true},
			})
		case "/api/v3/episodefile":
			_ = json.NewEncoder(w).Encode([]arr.EpisodeFile{})
		case "/api/v3/queue":
			_ = json.NewEncoder(w).Encode(arr.QueuePage{Page: 1, PageSize: 250, TotalRecords: 0, Records: []arr.QueueRecord{}})
		case "/api/v3/history/since":
			_ = json.NewEncoder(w).Encode([]arr.HistoryRecord{})
		case "/api/v3/command":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sonarrCommands = append(sonarrCommands, body)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer sonarrSrv.Close()

	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	srvRec := db.ServerRecord{ID: "plex", Name: "Plex", Kind: "plex", URL: "http://plex:32400", Config: config.DefaultScannerConfig(), Enabled: true, CreatedAt: now.Unix()}
	_ = database.UpsertServer(srvRec)
	w := newServerWorker(database, srvRec, &mockMediaAdapter{})
	w.transferKey = [32]byte{7, 7, 7, 7}

	arrCfg := config.DefaultArrConfig()
	arrCfg.Enabled = true
	arrCfg.Hunter.Enabled = true
	arrCfg.Hunter.MissingBurstCount = 5
	arrCfg.Hunter.RecentGrabWindowHours = 24
	arrCfg.Hunter.PostReleaseGraceHours = 6
	arrCfg.Hunter.SonarrSearchMode = "smart"
	arrCfg.Hunter.SearchDelaySeconds = 0
	arrCfg.Instances = []config.ArrInstance{
		{Name: "Radarr", Kind: "radarr", URL: radarrSrv.URL, APIKey: "k", SSLVerify: true, Enabled: true, Library: "Movies"},
		{Name: "Sonarr", Kind: "sonarr", URL: sonarrSrv.URL, APIKey: "k", SSLVerify: true, Enabled: true, Library: "TV"},
	}
	_ = w.SetArrSettings(arrCfg)

	ctx := context.Background()
	if _, err := w.SyncArrCatalogNow(ctx, "admin"); err != nil {
		t.Fatalf("SyncArrCatalogNow: %v", err)
	}

	// Verify Movie 1 got true CF score 1900 (CutoffMet=true) from /api/v3/moviefile enrichment!
	items, err := database.QueryArrItems(db.ArrItemQuery{ServerID: "plex", Mode: "all", Instance: "Radarr"})
	if err != nil {
		t.Fatal(err)
	}
	foundEnriched := false
	for _, it := range items.Items {
		if it.ExternalID == 1 {
			foundEnriched = true
			if it.CustomFormatScore != 1900 || !it.CutoffMet {
				t.Fatalf("expected movie 1 enriched to score 1900 CutoffMet=true, got score=%d met=%v", it.CustomFormatScore, it.CutoffMet)
			}
		}
	}
	if !foundEnriched {
		t.Fatal("movie 1 not found after sync")
	}

	// Run missing hunt:
	// - Radarr: skips Movie 2 (recently grabbed) & Movie 3 (in 6h grace window) -> searches ONLY Movie 4!
	// - Sonarr (smart mode): groups S01E01 + S01E02 into ONE SeasonSearch(seriesId=7, seasonNumber=1),
	//   and searches S02E01 as EpisodeSearch([703])!
	if _, err := w.RunArrHuntNow(ctx, "missing", "system"); err != nil {
		t.Fatalf("RunArrHuntNow: %v", err)
	}
	if len(radarrSearched) != 1 || radarrSearched[0] != 4 {
		t.Fatalf("expected Radarr to search only Movie 4 (skipping recent grab & grace window), got %v", radarrSearched)
	}
	if len(sonarrCommands) != 2 {
		t.Fatalf("expected 2 Sonarr commands (1 SeasonSearch + 1 EpisodeSearch), got %+v", sonarrCommands)
	}
	hasSeasonSearch, hasEpisodeSearch := false, false
	for _, cmd := range sonarrCommands {
		if cmd["name"] == "SeasonSearch" && int(cmd["seasonNumber"].(float64)) == 1 {
			hasSeasonSearch = true
		}
		if cmd["name"] == "EpisodeSearch" {
			hasEpisodeSearch = true
		}
	}
	if !hasSeasonSearch || !hasEpisodeSearch {
		t.Fatalf("expected SeasonSearch(S1) + EpisodeSearch(S2E1), got %+v", sonarrCommands)
	}
}

func TestTerminalDownloadFailureDoesNotWaitForStallStrikes(t *testing.T) {
	cfg := config.DefaultArrConfig().Cleaner
	instance := config.ArrInstance{Name: "Radarr", Kind: "radarr"}
	failed := arr.QueueRecord{ID: 1, Status: "failed", SizeLeft: 100}
	strike, _, remove, _ := evaluateQueueRecord("plex", instance, cfg, failed, nil, 1)
	if !remove || strike.LastStrikeKind != "download_failed" || !cfg.RemoveFromClient {
		t.Fatalf("terminal download failure did not request default removal: %+v", strike)
	}
	failed.Status, failed.TrackedDownloadState = "failed", "importBlocked"
	failed.ErrorMessage = "Could not import"
	strike, _, remove, _ = evaluateQueueRecord("plex", instance, cfg, failed, nil, 1)
	if remove || strike.LastStrikeKind != "import_failed" {
		t.Fatalf("import issue bypassed its strike threshold: %+v", strike)
	}
}

func TestQueuedDownloadDoesNotAccumulateStallStrikes(t *testing.T) {
	cfg := config.DefaultArrConfig().Cleaner
	instance := config.ArrInstance{Name: "Radarr", Kind: "radarr"}
	record := arr.QueueRecord{ID: 1, Status: "queued", TrackedDownloadState: "downloading", SizeLeft: 100}
	previous := &db.ArrQueueStrike{LastCheckedAt: 1, SizeLeftBytes: 100}
	strike, struck, remove, _ := evaluateQueueRecord("plex", instance, cfg, record, previous, 601)
	if struck || remove || strike.StalledStrikes != 0 {
		t.Fatalf("ordinary queue wait was treated as a stalled transfer: %+v", strike)
	}
}

func TestCleanerPreservesTailStrikesAcrossIncompleteQueue(t *testing.T) {
	var mu sync.Mutex
	incomplete := false
	deleted := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodDelete {
			if r.URL.Path != "/api/v3/queue/2001" || r.URL.Query().Get("removeFromClient") != "true" {
				t.Errorf("unexpected removal: %s", r.URL)
			}
			deleted++
			w.WriteHeader(http.StatusOK)
			return
		}
		var page int
		fmt.Sscan(r.URL.Query().Get("page"), &page)
		if page < 1 || page > 9 {
			http.Error(w, "invalid page", 400)
			return
		}
		result := arr.QueuePage{Page: page, PageSize: 250, TotalRecords: 2002}
		for i := (page-1)*250 + 1; i <= min(page*250, 2002); i++ {
			rec := arr.QueueRecord{ID: int64(i), EpisodeID: int64(i), DownloadID: fmt.Sprint(i), Status: "paused", TrackedDownloadState: "downloading"}
			if i > 2000 {
				if incomplete {
					break
				}
				rec.DownloadID = "tail-pack"
				rec.Status = "completed"
				rec.TrackedDownloadState = "importPending"
				rec.TrackedDownloadStatus = "warning"
				rec.ErrorMessage = "Not a Custom Format upgrade for existing episode file(s)"
			}
			result.Records = append(result.Records, rec)
		}
		_ = json.NewEncoder(w).Encode(result)
	}))
	defer server.Close()
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	srv := db.ServerRecord{ID: "plex", Name: "Plex", Kind: "plex", URL: "http://plex:32400", Config: config.DefaultScannerConfig(), Enabled: true}
	if err = database.UpsertServer(srv); err != nil {
		t.Fatal(err)
	}
	worker := newServerWorker(database, srv, &mockMediaAdapter{})
	worker.transferKey = [32]byte{5}
	cfg := config.DefaultArrConfig()
	cfg.Enabled = true
	cfg.Cleaner.Enabled = true
	cfg.Cleaner.ImportFailedMaxStrikes = 2
	cfg.Cleaner.RemoveFromClient = true
	cfg.Instances = []config.ArrInstance{{Name: "Sonarr", Kind: "sonarr", URL: server.URL, APIKey: "k", Enabled: true, Library: "TV"}}
	if err = worker.SetArrSettings(cfg); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		mu.Lock()
		incomplete = i == 1
		mu.Unlock()
		_, struck, removed, err := worker.RunArrCleanerNow(context.Background(), "system")
		if err != nil {
			t.Fatal(err)
		}
		s, err := database.GetArrQueueStrike("plex", "Sonarr", "tail-pack")
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 && (removed != 0 || s == nil || s.ImportStrikes != 1 || struck != 1-i) {
			t.Fatalf("pass %d: struck %d removed %d strike %+v", i, struck, removed, s)
		}
		if i == 2 && (removed != 1 || s != nil || struck != 1) {
			t.Fatalf("last pass: struck %d removed %d strike %+v", struck, removed, s)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if deleted != 1 {
		t.Fatalf("got %d deletions", deleted)
	}
}

func TestNonUpgradeRequiresUnanimousCompletedDownload(t *testing.T) {
	rec := arr.QueueRecord{ID: 1, EpisodeID: 1, DownloadID: "pack", Status: "completed", TrackedDownloadStatus: "warning", TrackedDownloadState: "importPending", StatusMessages: []arr.QueueStatusMessage{{Title: "main.mkv", Messages: []string{"Not a Custom Format upgrade for existing episode file(s). New: [x264]"}}}}
	if !rejectedNonUpgrade("sonarr", []arr.QueueRecord{rec, rec}) {
		t.Fatal("unambiguous episode rejection missed")
	}
	movie := rec
	movie.MovieID = 1
	movie.StatusMessages = []arr.QueueStatusMessage{{Messages: []string{"Not a quality upgrade for existing movie file."}}}
	if !rejectedNonUpgrade("radarr", []arr.QueueRecord{movie}) {
		t.Fatal("movie rejection missed")
	}
	for _, change := range []func(*arr.QueueRecord){
		func(r *arr.QueueRecord) { r.Status = "downloading" },
		func(r *arr.QueueRecord) { r.TrackedDownloadState = "importing" },
		func(r *arr.QueueRecord) { r.SizeLeft = 1 },
		func(r *arr.QueueRecord) { r.DownloadID = "" },
		func(r *arr.QueueRecord) { r.EpisodeID = 0 },
		func(r *arr.QueueRecord) { r.ErrorMessage = "File still in use" },
		func(r *arr.QueueRecord) { r.StatusMessages = nil },
		func(r *arr.QueueRecord) {
			r.StatusMessages = []arr.QueueStatusMessage{{Title: rec.StatusMessages[0].Messages[0]}}
		},
		func(r *arr.QueueRecord) {
			r.StatusMessages = []arr.QueueStatusMessage{{Messages: []string{rec.StatusMessages[0].Messages[0], "Sample"}}}
		},
		func(r *arr.QueueRecord) {
			r.StatusMessages = []arr.QueueStatusMessage{{Title: partialImportTitles[0]}, rec.StatusMessages[0]}
		},
	} {
		other := rec
		change(&other)
		if rejectedNonUpgrade("sonarr", []arr.QueueRecord{rec, other}) {
			t.Fatalf("unsafe immediate rejection: %+v", other)
		}
	}
}

func TestCleanerNonUpgradeAndTimeout(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(fmt.Sprint(timeout), func(t *testing.T) {
			records := []arr.QueueRecord{
				{ID: 1, EpisodeID: 1, DownloadID: "rejected", Status: "completed", TrackedDownloadStatus: "warning", TrackedDownloadState: "importPending", StatusMessages: []arr.QueueStatusMessage{{Messages: []string{"Not a Custom Format upgrade for existing episode file(s). New: [x264]"}}}},
				{ID: 2, EpisodeID: 2, DownloadID: "temporary", Status: "completed", TrackedDownloadStatus: "warning", TrackedDownloadState: "importPending", ErrorMessage: "No files found are eligible for import"},
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_ = json.NewEncoder(w).Encode(arr.QueuePage{Page: 1, PageSize: 250, TotalRecords: len(records), Records: records})
					return
				}
				if r.Method != http.MethodDelete || r.URL.Path != "/api/v3/queue/1" || r.URL.Query().Get("skipRedownload") != "true" || r.URL.Query().Get("removeFromClient") != "true" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				if timeout {
					<-r.Context().Done()
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			cfg := config.DefaultScannerConfig()
			a := config.DefaultArrConfig()
			a.Enabled = true
			a.Cleaner.Enabled = true
			a.Cleaner.ImportFailedMaxStrikes = 7
			a.Cleaner.TriggerRedownload = true
			a.Cleaner.RemoveFromClient = true
			a.Instances = []config.ArrInstance{{Name: "Sonarr", Kind: "sonarr", Enabled: true, URL: server.URL, APIKey: "test", Library: "TV"}}
			cfg.Arr = &a
			worker, d := newTestWorker(t, &mockMediaAdapter{}, cfg)
			limit := time.Second
			if timeout {
				limit = 100 * time.Millisecond
			}
			checked, struck, removed, err := worker.runArrCleaner(t.Context(), "system", limit)
			if (err != nil) != timeout || checked != 2 || struck != 2 || (!timeout && removed != 1) || (timeout && removed != 0) {
				t.Fatalf("checked %d struck %d removed %d err %v", checked, struck, removed, err)
			}
			st, err := d.GetArrQueueStrike(worker.rec.ID, "Sonarr", "temporary")
			if err != nil || st == nil || st.ImportStrikes != 1 {
				t.Fatalf("lost next strike %+v %v", st, err)
			}
		})
	}
}

func TestUsenetCheckingCannotConsumeTransferStrikes(t *testing.T) {
	cfg := config.DefaultArrConfig().Cleaner
	cfg.StalledEnabled, cfg.SlowEnabled = true, true
	cfg.StalledMaxStrikes = 3
	inst := config.ArrInstance{Name: "Sonarr", Kind: "sonarr"}
	for _, tc := range []struct {
		status, eta string
		left        int64
	}{
		{"downloading", "00:00:00", 100}, {"downloading", "00:01:00", 100}, {"downloading", "00:00:00", 50}, {"paused", "00:01:00", 50},
	} {
		rec := arr.QueueRecord{Status: tc.status, Protocol: "usenet", Size: 100, SizeLeft: float64(tc.left), TimeLeft: tc.eta, TrackedDownloadState: "downloading"}
		prev := &db.ArrQueueStrike{LastCheckedAt: 1, SizeLeftBytes: tc.left, StalledStrikes: 40, SlowStrikes: 5, LastStrikeKind: "stalled", LastStrikeReason: "old"}
		got, struck, remove, _ := evaluateQueueRecord("plex", inst, cfg, rec, prev, 301)
		if struck || remove || got.StalledStrikes != 0 || got.SlowStrikes != 0 || got.LastStrikeKind != "" || got.LastStrikeReason != "" {
			t.Fatalf("queue wait %+v: %+v", tc, got)
		}
	}
	rec := arr.QueueRecord{Status: "downloading", Protocol: "usenet", Size: 100, SizeLeft: 50, TimeLeft: "00:01:00"}
	prev := &db.ArrQueueStrike{LastCheckedAt: 1, SizeLeftBytes: 50, StalledStrikes: 2}
	if _, struck, remove, _ := evaluateQueueRecord("plex", inst, cfg, rec, prev, 301); !struck || !remove {
		t.Fatal("active stalled transfer lost its strike policy")
	}
	rec.Status = "failed"
	rec.SizeLeft = 100
	rec.TimeLeft = "00:00:00"
	if _, _, remove, _ := evaluateQueueRecord("plex", inst, cfg, rec, nil, 301); !remove {
		t.Fatal("terminal failure was protected as a queue wait")
	}
}
