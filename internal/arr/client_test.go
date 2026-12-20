package arr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseTimeLeft(t *testing.T) {
	cases := map[string]int64{
		"":                0,
		"00:05:30":        330,
		"01:00:00":        3600,
		"2.04:30:10":      2*86400 + 4*3600 + 30*60 + 10,
		"00:12:34.567890": 12*60 + 34,
		"invalid":         0,
	}
	for in, want := range cases {
		if got := ParseTimeLeft(in); got != want {
			t.Errorf("ParseTimeLeft(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestReleaseAndAirInfo(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	rel, ts := MovieReleaseInfo(Movie{Status: "released", IsAvailable: true, DigitalRelease: "2026-01-10T00:00:00Z"}, now)
	if !rel || ts == 0 {
		t.Fatalf("expected released movie with timestamp, got rel=%v ts=%d", rel, ts)
	}
	rel, _ = MovieReleaseInfo(Movie{Status: "announced", IsAvailable: false, DigitalRelease: "2027-01-01T00:00:00Z"}, now)
	if rel {
		t.Fatal("expected future announced movie to be unreleased")
	}
	rel, _ = MovieReleaseInfo(Movie{Status: "tba", Year: 2020}, now)
	if !rel {
		t.Fatal("expected older year movie without dates to be treated as released")
	}

	aired, epTs := EpisodeAirInfo(Episode{AirDateUtc: "2026-06-14T23:00:00Z"}, now)
	if !aired || epTs == 0 {
		t.Fatalf("expected past episode to be aired, got aired=%v ts=%d", aired, epTs)
	}
	aired, _ = EpisodeAirInfo(Episode{AirDateUtc: "2026-06-16T00:00:00Z"}, now)
	if aired {
		t.Fatal("expected future episode to be unaired")
	}
	aired, _ = EpisodeAirInfo(Episode{AirDateUtc: ""}, now)
	if aired {
		t.Fatal("expected TBA episode without air date to be unaired")
	}
}

func TestCombinedStatusMessageDedup(t *testing.T) {
	rec := QueueRecord{
		ErrorMessage: "Import failed",
		StatusMessages: []QueueStatusMessage{
			{Title: "file.mkv", Messages: []string{"Import failed", "No video files found"}},
			{Title: "Warning only", Messages: nil},
		},
	}
	got := rec.CombinedStatusMessage()
	if got != "Import failed | No video files found | Warning only" {
		t.Fatalf("unexpected CombinedStatusMessage: %q", got)
	}
}

func TestRadarrClientEndpoints(t *testing.T) {
	var gotDeleteQuery string
	var gotCommand map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "secret-key" {
			http.Error(w, "unauthorized secret-key", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/v3/system/status":
			_ = json.NewEncoder(w).Encode(SystemStatus{AppName: "Radarr", Version: "5.14.0"})
		case r.URL.Path == "/api/v3/qualityprofile":
			_ = json.NewEncoder(w).Encode([]QualityProfile{{ID: 1, Name: "HD-1080p", UpgradeAllowed: true, CutoffFormatScore: 1500}})
		case r.URL.Path == "/api/v3/movie":
			_ = json.NewEncoder(w).Encode([]Movie{{ID: 42, Title: "Dune", HasFile: true, Monitored: true, QualityProfileID: 1, MovieFile: &MovieFile{CustomFormatScore: 1200}}})
		case r.URL.Path == "/api/v3/queue" && r.Method == http.MethodGet:
			if r.URL.Query().Get("includeMovie") != "true" {
				http.Error(w, "missing includeMovie", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(QueuePage{Page: 1, PageSize: 250, TotalRecords: 1, Records: []QueueRecord{{ID: 99, Title: "Dune.mkv", DownloadID: "dl-99", Size: 1000, SizeLeft: 500}}})
		case r.URL.Path == "/api/v3/queue/99" && r.Method == http.MethodDelete:
			gotDeleteQuery = r.URL.RawQuery
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/v3/command" && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&gotCommand)
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	c := NewClient("radarr", srv.URL, "secret-key", true)

	st, err := c.SystemStatus(ctx)
	if err != nil || st.AppName != "Radarr" {
		t.Fatalf("SystemStatus failed: %+v %v", st, err)
	}
	profs, err := c.QualityProfiles(ctx)
	if err != nil || len(profs) != 1 || profs[0].CutoffFormatScore != 1500 {
		t.Fatalf("QualityProfiles failed: %+v %v", profs, err)
	}
	movies, err := c.Movies(ctx)
	if err != nil || len(movies) != 1 || movies[0].MovieFile.CustomFormatScore != 1200 {
		t.Fatalf("Movies failed: %+v %v", movies, err)
	}
	q, err := c.Queue(ctx)
	if err != nil || len(q) != 1 || q[0].DownloadID != "dl-99" {
		t.Fatalf("Queue failed: %+v %v", q, err)
	}
	if err := c.SearchMovies(ctx, []int64{42}); err != nil {
		t.Fatalf("SearchMovies failed: %v", err)
	}
	if gotCommand["name"] != "MoviesSearch" {
		t.Fatalf("expected MoviesSearch command, got %+v", gotCommand)
	}
	if err := c.DeleteQueueItem(ctx, 99, true, true, false, false); err != nil {
		t.Fatalf("DeleteQueueItem failed: %v", err)
	}
	if gotDeleteQuery != "blocklist=true&changeCategory=false&removeFromClient=true&skipRedownload=false" {
		t.Fatalf("unexpected delete query: %q", gotDeleteQuery)
	}
	// When changeCategory=true, removeFromClient must be forced false so torrents keep seeding
	if err := c.DeleteQueueItem(ctx, 99, true, true, true, true); err != nil {
		t.Fatalf("DeleteQueueItem(changeCategory) failed: %v", err)
	}
	if gotDeleteQuery != "blocklist=true&changeCategory=true&removeFromClient=false&skipRedownload=true" {
		t.Fatalf("unexpected changeCategory delete query: %q", gotDeleteQuery)
	}

	// Verify API key is redacted from error messages
	bad := NewClient("radarr", srv.URL, "wrong-secret-key", true)
	_, err = bad.SystemStatus(ctx)
	if err == nil {
		t.Fatal("expected 401 error")
	}
	if strings.Contains(err.Error(), "wrong-secret-key") {
		t.Fatalf("API key leaked into error: %v", err)
	}
}

func TestSonarrClientEndpointsAndPagination(t *testing.T) {
	var gotCommand map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/series":
			_ = json.NewEncoder(w).Encode([]Series{{ID: 7, Title: "Andor", Year: 2022, Monitored: true, QualityProfileID: 2}})
		case "/api/v3/episode":
			if r.URL.Query().Get("seriesId") != "7" {
				http.Error(w, "missing seriesId", 400)
				return
			}
			_ = json.NewEncoder(w).Encode([]Episode{{ID: 701, SeriesID: 7, EpisodeFileID: 801, SeasonNumber: 1, EpisodeNumber: 1, Title: "Kassa", HasFile: true, Monitored: true}})
		case "/api/v3/episodefile":
			_ = json.NewEncoder(w).Encode([]EpisodeFile{{ID: 801, SeriesID: 7, CustomFormatScore: 1400, QualityCutoffNotMet: false}})
		case "/api/v3/queue":
			if r.URL.Query().Get("includeUnknownSeriesItems") != "true" || r.URL.Query().Get("includeSeries") != "true" || r.URL.Query().Get("includeEpisode") != "true" {
				http.Error(w, "missing sonarr queue include flags", 400)
				return
			}
			page := r.URL.Query().Get("page")
			if page == "1" {
				recs := make([]QueueRecord, 250)
				for i := range recs {
					recs[i] = QueueRecord{ID: int64(i + 1), DownloadID: "dl"}
				}
				_ = json.NewEncoder(w).Encode(QueuePage{Page: 1, PageSize: 250, TotalRecords: 252, Records: recs})
			} else {
				_ = json.NewEncoder(w).Encode(QueuePage{Page: 2, PageSize: 250, TotalRecords: 252, Records: []QueueRecord{{ID: 251}, {ID: 252}}})
			}
		case "/api/v3/command":
			_ = json.NewDecoder(r.Body).Decode(&gotCommand)
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	c := NewClient("sonarr", srv.URL, "sonarr-key", true)

	series, err := c.Series(ctx)
	if err != nil || len(series) != 1 || series[0].Title != "Andor" {
		t.Fatalf("Series failed: %+v %v", series, err)
	}
	eps, err := c.Episodes(ctx, 7)
	if err != nil || len(eps) != 1 || eps[0].ID != 701 {
		t.Fatalf("Episodes failed: %+v %v", eps, err)
	}
	files, err := c.EpisodeFiles(ctx, 7)
	if err != nil || len(files) != 1 || files[0].CustomFormatScore != 1400 {
		t.Fatalf("EpisodeFiles failed: %+v %v", files, err)
	}
	q, err := c.Queue(ctx)
	if err != nil || len(q) != 252 {
		t.Fatalf("Queue pagination failed: len=%d err=%v", len(q), err)
	}
	if err := c.SearchEpisodes(ctx, []int64{701}); err != nil {
		t.Fatalf("SearchEpisodes failed: %v", err)
	}
	if gotCommand["name"] != "EpisodeSearch" {
		t.Fatalf("expected EpisodeSearch command, got %+v", gotCommand)
	}
	if err := c.SearchSeason(ctx, 7, 1); err != nil {
		t.Fatalf("SearchSeason failed: %v", err)
	}
	if gotCommand["name"] != "SeasonSearch" {
		t.Fatalf("expected SeasonSearch command, got %+v", gotCommand)
	}
}

func TestMovieFilesBatchingGrabHistoryAndManualImport(t *testing.T) {
	movieFileBatches := 0
	var gotManualCmd map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/moviefile":
			movieFileBatches++
			ids := r.URL.Query()["movieFileIds"]
			if len(ids) > 100 {
				http.Error(w, "too many ids", http.StatusRequestURITooLong)
				return
			}
			out := make([]MovieFile, 0, len(ids))
			for _, raw := range ids {
				var id int64
				_, _ = fmt.Sscanf(raw, "%d", &id)
				out = append(out, MovieFile{ID: id, CustomFormatScore: int(id * 10)})
			}
			_ = json.NewEncoder(w).Encode(out)
		case "/api/v3/history/since":
			if r.URL.Query().Get("eventType") != "1" {
				http.Error(w, "missing eventType=1", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode([]HistoryRecord{{ID: 1, MovieID: 42, EventType: "grabbed"}})
		case "/api/v3/command":
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode([]CommandStatus{{ID: 5, Name: "DownloadedMoviesScan", Status: "completed"}})
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotManualCmd)
			w.WriteHeader(http.StatusCreated)
		case "/api/v3/manualimport":
			if r.URL.Query().Get("downloadId") != "dl-fi" || r.URL.Query().Get("filterExistingFiles") != "true" {
				http.Error(w, "bad manualimport query", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode([]ManualImportCandidate{
				{Path: "/dl/Dune.mkv", DownloadID: "dl-fi", MovieID: 42},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	c := NewClient("radarr", srv.URL, "k", true)

	// 125 IDs must split into 2 batches (100 + 25)
	ids := make([]int64, 125)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	files, err := c.MovieFilesByIDs(ctx, ids)
	if err != nil || len(files) != 125 || movieFileBatches != 2 || files[125].CustomFormatScore != 1250 {
		t.Fatalf("MovieFilesByIDs failed: len=%d batches=%d score125=%d err=%v", len(files), movieFileBatches, files[125].CustomFormatScore, err)
	}

	grabs, err := c.GrabHistorySince(ctx, time.Now().Add(-24*time.Hour))
	if err != nil || len(grabs) != 1 || grabs[0].MovieID != 42 {
		t.Fatalf("GrabHistorySince failed: %+v %v", grabs, err)
	}

	cmds, err := c.Commands(ctx)
	if err != nil || len(cmds) != 1 || cmds[0].Name != "DownloadedMoviesScan" {
		t.Fatalf("Commands failed: %+v %v", cmds, err)
	}

	cands, err := c.ManualImportCandidates(ctx, "dl-fi")
	if err != nil || len(cands) != 1 || cands[0].ResolvedMovieID() != 42 {
		t.Fatalf("ManualImportCandidates failed: %+v %v", cands, err)
	}

	if err := c.TriggerManualImport(ctx, []ManualImportFile{{Path: "/dl/Dune.mkv", DownloadID: "dl-fi", MovieID: 42}}); err != nil {
		t.Fatalf("TriggerManualImport failed: %v", err)
	}
	if gotManualCmd["name"] != "ManualImport" || gotManualCmd["importMode"] != "auto" {
		t.Fatalf("unexpected ManualImport command: %+v", gotManualCmd)
	}
}

func TestQueueSnapshotBeyondEightPages(t *testing.T) {
	for _, kind := range []string{"sonarr", "radarr"} {
		for _, mode := range []string{"complete", "short", "duplicate", "changed", "oversized", "wrong page"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var page int
					fmt.Sscan(r.URL.Query().Get("page"), &page)
					if page < 1 || page > 10 {
						http.Error(w, "unexpected page", 400)
						return
					}
					result := QueuePage{Page: page, PageSize: 250, TotalRecords: 2384}
					for i := (page-1)*250 + 1; i <= min(page*250, 2384); i++ {
						rec := QueueRecord{ID: int64(i), DownloadID: fmt.Sprint(i)}
						if i > 2352 {
							rec.TrackedDownloadState = "importPending"
							rec.TrackedDownloadStatus = "warning"
						}
						result.Records = append(result.Records, rec)
					}
					if mode == "oversized" {
						result.TotalRecords = 1000000
					}
					if page == 9 {
						switch mode {
						case "short":
							result.Records = result.Records[:20]
						case "duplicate":
							result.Records[0].ID = 1
						case "changed":
							result.TotalRecords++
						case "wrong page":
							result.Page--
						}
					}
					_ = json.NewEncoder(w).Encode(result)
				}))
				defer srv.Close()
				records, err := NewClient(kind, srv.URL, "test", true).Queue(context.Background())
				if mode != "complete" {
					if err == nil || records != nil {
						t.Fatalf("partial queue escaped: %d rows, %v", len(records), err)
					}
					return
				}
				if err != nil || len(records) != 2384 || records[2352].TrackedDownloadStatus != "warning" || records[2383].ID != 2384 {
					t.Fatalf("queue tail lost: %d rows, %v", len(records), err)
				}
			})
		}
	}
}
