package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/demo"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/fabsau/sweeparr/internal/media"
)

func TestArrAPIEndpointsInDemoMode(t *testing.T) {
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer database.Close()

	env, err := demo.Config()
	if err != nil {
		t.Fatalf("demo config: %v", err)
	}
	adapter, err := demo.Seed(database, env)
	if err != nil {
		t.Fatalf("demo seed: %v", err)
	}
	mgr, err := engine.NewManager(database, env, func(db.ServerRecord, string) media.Adapter {
		return adapter
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	defer mgr.StopAll()

	authSvc, err := auth.NewService(database, env)
	if err != nil {
		t.Fatalf("auth svc: %v", err)
	}
	router := NewRouter(database, authSvc, mgr, nil)

	// Create an admin API key for clean test auth
	rawKey, _, err := authSvc.CreateAPIKey(demo.UserID, "arr-test", []string{"read", "scan", "admin"}, nil, nil, 0)
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}

	req := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		r := httptest.NewRequest(method, path, &buf)
		r.Header.Set("Authorization", "Bearer "+rawKey)
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}

	// 1. Counts
	w := req(http.MethodGet, "/api/servers/"+demo.ServerID+"/arr/counts", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /arr/counts: %d %s", w.Code, w.Body.String())
	}
	var counts db.ArrCounts
	_ = json.Unmarshal(w.Body.Bytes(), &counts)
	if counts.Missing < 2 || counts.CutoffUnmet < 2 || counts.Strikes < 2 {
		t.Fatalf("unexpected demo counts: %+v", counts)
	}

	// 2. Overview items filtered by arr_status=cutoff_unmet
	w = req(http.MethodGet, "/api/servers/"+demo.ServerID+"/items?arr_status=cutoff_unmet", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /items?arr_status=cutoff_unmet: %d %s", w.Code, w.Body.String())
	}
	var itemPage db.ItemPage
	_ = json.Unmarshal(w.Body.Bytes(), &itemPage)
	if itemPage.Total == 0 || itemPage.Items[0].Arr == nil || itemPage.Items[0].Arr.CutoffMet {
		t.Fatalf("expected unmet items with Arr enrichment, got %+v", itemPage)
	}

	// 3. Missing items list + Hunt burst
	w = req(http.MethodGet, "/api/servers/"+demo.ServerID+"/arr/items?mode=missing", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /arr/items?mode=missing: %d %s", w.Code, w.Body.String())
	}
	w = req(http.MethodPost, "/api/servers/"+demo.ServerID+"/arr/hunt", map[string]any{"mode": "missing"})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /arr/hunt: %d %s", w.Code, w.Body.String())
	}

	// 4. Cleaner queue + run + remove
	w = req(http.MethodGet, "/api/servers/"+demo.ServerID+"/arr/cleaner/queue", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /arr/cleaner/queue: %d %s", w.Code, w.Body.String())
	}
	w = req(http.MethodPost, "/api/servers/"+demo.ServerID+"/arr/cleaner/run", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /arr/cleaner/run: %d %s", w.Code, w.Body.String())
	}
	w = req(http.MethodPost, "/api/servers/"+demo.ServerID+"/arr/cleaner/remove", map[string]any{
		"instance_name": "Radarr",
		"download_id":   "demo-slow-3",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /arr/cleaner/remove: %d %s", w.Code, w.Body.String())
	}

	// 5. Settings GET + Test connection
	w = req(http.MethodGet, "/api/servers/"+demo.ServerID+"/arr/settings", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /arr/settings: %d %s", w.Code, w.Body.String())
	}
	w = req(http.MethodPost, "/api/servers/"+demo.ServerID+"/arr/test", config.ArrInstance{
		Name: "Radarr", Kind: "radarr", URL: "https://radarr.example.invalid", SSLVerify: true, Enabled: true,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /arr/test: %d %s", w.Code, w.Body.String())
	}
	_ = time.Now()
}

func TestArrEndToEndWithLiveMockSonarrRadarrAndRBAC(t *testing.T) {
	var deletedIDs []string
	var searchedMovies []int64
	radarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "live-radarr-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/v3/system/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"appName": "Radarr", "instanceName": "Radarr 4K", "version": "5.14.0"})
		case r.URL.Path == "/api/v3/qualityprofile":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "name": "UHD", "upgradeAllowed": true, "cutoffFormatScore": 1500}})
		case r.URL.Path == "/api/v3/movie":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id": 101, "title": "Dune", "year": 2021, "monitored": true, "hasFile": true, "isAvailable": true, "status": "released", "qualityProfileId": 1,
					"movieFile": map[string]any{"id": 1, "path": "/data/movies/Dune/Dune.mkv", "size": 20000, "customFormatScore": 800, "qualityCutoffNotMet": false, "quality": map[string]any{"quality": map[string]any{"id": 1, "name": "WEBDL-1080p"}}},
				},
				{
					"id": 102, "title": "Missing Movie", "year": 2024, "monitored": true, "hasFile": false, "isAvailable": true, "status": "released", "qualityProfileId": 1,
				},
			})
		case r.URL.Path == "/api/v3/queue" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"page": 1, "pageSize": 250, "totalRecords": 1,
				"records": []map[string]any{{
					"id": 777, "movieId": 102, "title": "Missing.Movie.2024.BAD", "protocol": "torrent",
					"downloadClient": "qBittorrent", "downloadId": "hash-777",
					"status": "completed", "trackedDownloadStatus": "error", "trackedDownloadState": "importFailed",
					"errorMessage": "Invalid video file", "size": 5000, "sizeleft": 0,
				}},
			})
		case r.URL.Path == "/api/v3/queue/777" && r.Method == http.MethodDelete:
			deletedIDs = append(deletedIDs, r.URL.RawQuery)
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/v3/command" && r.Method == http.MethodPost:
			var body struct {
				MovieIDs []int64 `json:"movieIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			searchedMovies = append(searchedMovies, body.MovieIDs...)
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

	env := config.EnvConfig{
		Port: "8080", RPID: "localhost", RPOrigins: []string{"http://localhost:8080"}, SessionTTL: time.Hour,
		MasterKey: [32]byte{1, 2, 3, 4, 5, 6, 7, 8},
	}
	srvRec := db.ServerRecord{
		ID: "main", Name: "Main Plex", Kind: "plex", URL: "http://plex.local:32400",
		Config: config.DefaultScannerConfig(), Enabled: true, CreatedAt: time.Now().Unix(),
	}
	if err := database.UpsertServer(srvRec); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertItems("main", []db.MediaItem{
		{Key: "k1", RatingKey: "k1", Library: "Movies", Kind: "movie", Title: "Dune", Status: "complete", Parts: []string{"/media/movies/Dune/Dune.mkv"}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []struct{ id, role string }{{"u-admin", auth.RoleAdmin}, {"u-op", auth.RoleOperator}, {"u-view", auth.RoleViewer}} {
		if err := database.CreateUser(db.User{ID: u.id, Username: u.id, Role: u.role, CanCreateAPIKeys: true, CreatedAt: time.Now().Unix()}); err != nil {
			t.Fatal(err)
		}
	}

	adapter := &demo.Adapter{}
	mgr, err := engine.NewManager(database, env, func(db.ServerRecord, string) media.Adapter { return adapter })
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.StopAll()

	authSvc, err := auth.NewService(database, env)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(database, authSvc, mgr, nil)

	adminKey, _, _ := authSvc.CreateAPIKey("u-admin", "adm", []string{"read", "scan", "admin"}, nil, nil, 0)
	opKey, _, _ := authSvc.CreateAPIKey("u-op", "op", []string{"read", "scan"}, nil, nil, 0)
	viewKey, _, _ := authSvc.CreateAPIKey("u-view", "view", []string{"read"}, nil, nil, 0)

	do := func(key, method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		r := httptest.NewRequest(method, path, &buf)
		r.Header.Set("Authorization", "Bearer "+key)
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}

	// RBAC: Viewer can read counts, cannot trigger sync or read admin settings
	if w := do(viewKey, http.MethodGet, "/api/servers/main/arr/counts", nil); w.Code != http.StatusOK {
		t.Fatalf("viewer GET counts: %d", w.Code)
	}
	if w := do(viewKey, http.MethodPost, "/api/servers/main/arr/sync", nil); w.Code != http.StatusForbidden {
		t.Fatalf("viewer POST sync should be 403, got %d", w.Code)
	}
	if w := do(opKey, http.MethodGet, "/api/servers/main/arr/settings", nil); w.Code != http.StatusForbidden {
		t.Fatalf("operator GET settings should be 403, got %d", w.Code)
	}

	// Configure Arr settings directly via worker (simulating verified admin save) and test connection via HTTP
	arrCfg := config.DefaultArrConfig()
	arrCfg.Enabled = true
	arrCfg.Hunter.Enabled = true
	arrCfg.Hunter.SearchDelaySeconds = 0
	arrCfg.Cleaner.Enabled = true
	arrCfg.Cleaner.ImportFailedMaxStrikes = 2
	arrCfg.Instances = []config.ArrInstance{{
		Name: "Radarr 4K", Kind: "radarr", URL: radarrSrv.URL, APIKey: "live-radarr-key", SSLVerify: true, Enabled: true, Library: "Movies",
		PathMappings: []config.PathMapping{{Remote: "/data/movies", Local: "/media/movies"}},
	}}
	if err := mgr.GetWorker("main").SetArrSettings(arrCfg); err != nil {
		t.Fatalf("SetArrSettings: %v", err)
	}

	// Admin connection probe hits real mock Radarr /api/v3/system/status
	if w := do(adminKey, http.MethodPost, "/api/servers/main/arr/test", config.ArrInstance{
		Name: "Radarr 4K", Kind: "radarr", URL: radarrSrv.URL, SSLVerify: true, Enabled: true,
	}); w.Code != http.StatusOK {
		t.Fatalf("POST /arr/test with preserved key: %d %s", w.Code, w.Body.String())
	}

	// Operator triggers real sync -> imports 2 movies, links Dune via path mapping
	if w := do(opKey, http.MethodPost, "/api/servers/main/arr/sync", nil); w.Code != http.StatusOK {
		t.Fatalf("POST /arr/sync: %d %s", w.Code, w.Body.String())
	}

	// Overview CSV export includes Arr columns with Dune's 800/1500 score
	w := do(viewKey, http.MethodGet, "/api/servers/main/export?format=csv", nil)
	if w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte("arr_cf_score")) || !bytes.Contains(w.Body.Bytes(), []byte("800,1500,false")) {
		t.Fatalf("CSV export missing Arr score columns: %d %s", w.Code, w.Body.String())
	}

	// Operator runs cutoff burst -> hits real mock Radarr MoviesSearch for movie 101 (Dune)
	if w := do(opKey, http.MethodPost, "/api/servers/main/arr/hunt", map[string]any{"mode": "cutoff"}); w.Code != http.StatusOK {
		t.Fatalf("POST /arr/hunt cutoff: %d %s", w.Code, w.Body.String())
	}
	if len(searchedMovies) != 1 || searchedMovies[0] != 101 {
		t.Fatalf("expected Radarr MoviesSearch [101], got %v", searchedMovies)
	}

	// Run cleaner twice -> strike 1/2 then strike 2/2 deletes via Radarr API with blocklist + redownload
	if w := do(opKey, http.MethodPost, "/api/servers/main/arr/cleaner/run", nil); w.Code != http.StatusOK {
		t.Fatalf("cleaner pass 1: %d", w.Code)
	}
	if len(deletedIDs) != 0 {
		t.Fatalf("expected no delete after strike 1, got %v", deletedIDs)
	}
	if w := do(opKey, http.MethodPost, "/api/servers/main/arr/cleaner/run", nil); w.Code != http.StatusOK {
		t.Fatalf("cleaner pass 2: %d", w.Code)
	}
	if len(deletedIDs) != 1 || deletedIDs[0] != "blocklist=true&changeCategory=false&removeFromClient=true&skipRedownload=false" {
		t.Fatalf("expected Radarr DELETE queue call, got %v", deletedIDs)
	}

	// Pause-all pauses Arr automation too
	if w := do(opKey, http.MethodPost, "/api/servers/main/control/pause-all", map[string]any{"paused": true}); w.Code != http.StatusOK {
		t.Fatalf("pause-all: %d", w.Code)
	}
	if st := mgr.GetWorker("main").ArrState(); st == nil || !st.Paused {
		t.Fatalf("expected Arr paused after pause-all, got %+v", st)
	}

	// Exports for arr items and actions return 200
	if w := do(viewKey, http.MethodGet, "/api/servers/main/arr/items/export?format=csv&mode=all", nil); w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte("Dune")) {
		t.Fatalf("arr items CSV export failed: %d", w.Code)
	}
	if w := do(viewKey, http.MethodGet, "/api/servers/main/arr/actions/export?format=json", nil); w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte("cleanup_remove")) {
		t.Fatalf("arr actions JSON export failed: %d", w.Code)
	}
}
