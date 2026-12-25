package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
	"github.com/fabsau/sweeparr/internal/media/plex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFLIX116CreditRetryBudget(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"credits", "deep_analysis"}}
	cfg.MaxAttempts = 3
	item := db.MediaItem{Key: "Series:1", RatingKey: "1", Library: "Series", Kind: "episode", Title: "Test", Status: "pending", Missing: []string{"deep_analysis"}, FileParts: []db.MediaFilePart{{Key: "old", Size: 100}, {Key: "target", Size: 100}}, VersionMissing: map[string][]string{"old": {}, "target": {"credits", "deep_analysis"}}}
	target, ok := versionView(&item, item.FileParts[1])
	if !ok {
		t.Fatal("missing scoped view")
	}
	w, d := newTestWorker(t, newCoordAdapter(item), cfg)
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	version := analysisVersion(target, nil)
	p := db.AnalysisProgress{Version: version, Caps: map[string]db.CapabilityAttempt{"credits": {Attempts: 1, Requested: time.Now().Unix()}}}
	if err := d.SaveAnalysisProgress(w.rec.ID, item.Key, p); err != nil {
		t.Fatal(err)
	}
	res := db.AnalysisReservation{ServerID: w.rec.ID, OperationID: "credits-1", Provider: "plex", Capability: "credits", ItemKey: item.Key, Library: item.Library, RatingKey: item.RatingKey, PartKey: "target", FileVersion: version, Attempt: 1, Lifecycle: "submitted", StartDeadlineAt: 1}
	if ok, _, err := d.ReserveAnalysisSlot(res); err != nil || !ok {
		t.Fatal(err)
	}
	w.reconcileReservation(t.Context(), cfg)
	got, err := d.AnalysisProgress(w.rec.ID, item.Key, version)
	if err != nil {
		t.Fatal(err)
	}
	if got.Caps["credits"].Attempts != 1 {
		t.Errorf("lost credit attempt after unrelated item-level marker: %+v", got.Caps)
	}
}

func TestFLIX116SouthParkIndependentWorkAfterCreditsExhausted(t *testing.T) {
	fake := newFakeMPG(t, "srv-1")
	cfg, video := mpgTestSetup(t, fake.server.URL)
	cfg.LibraryCapabilities = map[string][]string{"Series": {"credits", "loudness", "voice", "previews"}}
	cfg.MaxAttempts = 3

	ep := db.MediaItem{
		Key: "Series:445700", RatingKey: "445700", Library: "Series", Kind: "episode",
		Title: "A Scause for Applause", GrandparentTitle: "South Park", SeasonKey: "s16",
		ParentIndex: 16, ItemIndex: 13, Status: "pending",
		Missing:   []string{"credits", "loudness", "voice", "previews"},
		FileParts: []db.MediaFilePart{{Path: video, Key: "p891415", Size: 10}},
	}
	ad := newCoordAdapter(ep)
	w, d := newTestWorker(t, ad, cfg)
	w.startDeadline = 0
	w.verifyGrace = 0
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{ep}); err != nil {
		t.Fatal(err)
	}

	// Exhaust credits (3 attempts).
	version := analysisVersion(&ep, nil)
	_ = d.SaveAnalysisProgress(w.rec.ID, ep.Key, db.AnalysisProgress{
		Version: version,
		Caps:    map[string]db.CapabilityAttempt{"credits": {Attempts: 3, Requested: time.Now().Unix()}},
	})
	res := db.AnalysisReservation{
		ServerID: w.rec.ID, OperationID: "credits-3", Provider: "plex", Capability: "credits",
		SubjectKind: "item", SubjectKey: ep.Key, ItemKey: ep.Key, RatingKey: ep.RatingKey,
		Library: ep.Library, PartKey: "p891415", FileVersion: version, Attempt: 3,
		Lifecycle: "submitted", StartDeadlineAt: 1,
	}
	_, _, _ = d.ReserveAnalysisSlot(res)
	w.reconcileReservation(t.Context(), cfg)

	// Without catalog refresh or operator action, restart worker and run independent capabilities serially.
	w2 := newServerWorker(d, w.rec, ad)
	w2.startDeadline = 0
	w2.verifyGrace = 0

	// 1. Loudness
	got, _ := d.GetItem(w.rec.ID, ep.Key)
	w2.processItem(got, cfg)
	ad.setMissing(ep.RatingKey, []string{"credits", "voice", "previews"})
	w2.reconcileReservation(t.Context(), cfg)

	// 2. Voice
	got, _ = d.GetItem(w.rec.ID, ep.Key)
	w2.processItem(got, cfg)
	ad.setMissing(ep.RatingKey, []string{"credits", "previews"})
	w2.reconcileReservation(t.Context(), cfg)

	// 3. Previews via MPG (exactly 1 GPU submission, 0 4th credits request)
	got, _ = d.GetItem(w.rec.ID, ep.Key)
	w2.processItem(got, cfg)
	if fake.submitCount.Load() != 1 {
		t.Fatalf("expected 1 MPG preview submission after credits exhausted, got %d", fake.submitCount.Load())
	}
	fake.mu.Lock()
	fake.jobs["mpg-job-1"]["status"] = "completed"
	fake.mu.Unlock()
	ad.setMissing(ep.RatingKey, []string{"credits"})
	w2.reconcileReservation(t.Context(), cfg)

	// Verify 0 additional credits requests were sent, and item remains incomplete (upload blocked).
	for _, tr := range ad.triggerNames() {
		if strings.HasSuffix(tr, ":credits") {
			t.Fatalf("sent 4th credits request after exhaustion: %v", ad.triggerNames())
		}
	}
	got, _ = d.GetItem(w.rec.ID, ep.Key)
	if got.Status == "complete" {
		t.Fatalf("upload gate must remain blocked while required credits are unresolved: %+v", got)
	}
}

func TestFLIX116SeasonIntroFiveOutcomesFakeClock(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(ad *coordAdapter, e1, e2 db.MediaItem)
		wantErr   string
		wantFixed bool
	}{
		{
			name:    "no_activity",
			setup:   func(ad *coordAdapter, _, _ db.MediaItem) {},
			wantErr: "never_started:",
		},
		{
			name: "unrelated_activity",
			setup: func(ad *coordAdapter, _, _ db.MediaItem) {
				ad.setActivities(media.ActivityInfo{Type: "media.generate.credits", Subtitle: "Other Show S01 E01"})
			},
			wantErr: "observed unrelated:",
		},
		{
			name: "telemetry_unavailable",
			setup: func(ad *coordAdapter, _, _ db.MediaItem) {
				ad.setActivitiesErr(errors.New("plex 503"))
			},
			wantErr: "telemetry_unavailable:",
		},
		{
			name: "completed_between_polls",
			setup: func(ad *coordAdapter, e1, _ db.MediaItem) {
				ad.setMissing(e1.RatingKey, nil)
			},
			wantFixed: true,
		},
		{
			name: "observed_no_markers",
			setup: func(ad *coordAdapter, e1, _ db.MediaItem) {
				ad.setActivities(media.ActivityInfo{Type: "media.generate.intros", Subtitle: "South Park S13"})
			},
			wantErr: "unresolved:",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultScannerConfig()
			cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
			cfg.MaxAttempts = 1
			e1 := makeEpisode("Series", "1", "South Park", 13, 1, "s13", "intro")
			e2 := makeEpisode("Series", "2", "South Park", 13, 2, "s13", "intro")
			ad := newCoordAdapter(e1, e2)
			w, d := newTestWorker(t, ad, cfg)
			now := time.Unix(1700000000, 0)
			w.nowFn = func() time.Time { return now }
			w.seasonQuietWindow = 0
			w.startDeadline = 45 * time.Second
			w.verifyGrace = 0
			_ = d.UpsertItems(w.rec.ID, []db.MediaItem{e1, e2})

			w.processItem(&e1, cfg)
			// Align start deadline to fake clock.
			res, _ := d.GetAnalysisReservation(w.rec.ID)
			res.SubmittedAt = now.Unix()
			res.StartDeadlineAt = now.Unix() + 45
			_ = d.UpdateAnalysisReservation(*res)

			tc.setup(ad, e1, e2)
			// First reconcile observes activity or telemetry error before deadline.
			now = now.Add(10 * time.Second)
			w.reconcileReservation(t.Context(), cfg)

			// For observed_no_markers, clear activity so it finishes verifying.
			if tc.name == "observed_no_markers" {
				ad.setActivities()
				now = now.Add(5 * time.Second)
				w.reconcileReservation(t.Context(), cfg)
				w.reconcileReservation(t.Context(), cfg)
			} else if tc.name == "telemetry_unavailable" {
				// Clear telemetry error after deadline so finish runs with recorded TelemetryErrors > 0.
				ad.setActivitiesErr(nil)
				now = now.Add(40 * time.Second)
				w.reconcileReservation(t.Context(), cfg)
			} else {
				now = now.Add(40 * time.Second)
				w.reconcileReservation(t.Context(), cfg)
			}

			got1, _ := d.GetItem(w.rec.ID, e1.Key)
			got2, _ := d.GetItem(w.rec.ID, e2.Key)
			if tc.wantFixed {
				if got1.Status != "complete" || got2.Status == "complete" {
					t.Fatalf("completed_between_polls must credit only exact verified member: e1=%s e2=%s", got1.Status, got2.Status)
				}
				return
			}
			batch, _ := d.GetSeasonBatch(w.rec.ID, "Series", "s13")
			if batch == nil || !strings.Contains(batch.LastError, tc.wantErr) {
				t.Fatalf("case %s expected %q in batch.LastError, got %+v", tc.name, tc.wantErr, batch)
			}
		})
	}
}

func TestFLIX117AlternatingEpisode(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		name := "deadline"
		if exhausted {
			name = "budget"
		}
		t.Run(name, func(t *testing.T) {
			cfg := config.DefaultScannerConfig()
			cfg.MaxAttempts = 3
			cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
			a := makeEpisode("Series", "1", "Example", 1, 1, "s1", "intro")
			b := makeEpisode("Series", "2", "Example", 1, 2, "s1", "intro")
			w, d := newTestWorker(t, newCoordAdapter(a, b), cfg)
			w.seasonQuietWindow = 20 * time.Second
			w.seasonMaxWait = 90 * time.Second
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{a, b}); err != nil {
				t.Fatal(err)
			}
			jobs := []db.UploadJob{}
			for _, e := range []db.MediaItem{a, b} {
				j := db.UploadJob{ItemKey: e.Key, Library: e.Library, Path: e.FileParts[0].Path, Identity: "id-" + e.Key, Status: "waiting_scan", Kind: "upload", Bytes: e.Bytes}
				if ok, err := d.AddUpload(w.rec.ID, j); err != nil || !ok {
					t.Fatalf("fixture %v %v", ok, err)
				}
				jobs = append(jobs, j)
			}
			now := time.Unix(1700000000, 0)
			first, err := w.evaluateSeasonIntro(&a, cfg, jobs[:1], now)
			if err != nil || first.batch == nil {
				t.Fatalf("initial decision: %v", err)
			}
			batch := *first.batch
			batch.LastRequestedAt = now.Unix() - 300
			if exhausted {
				batch.Attempts = 3
				batch.Exhausted = true
				batch.ExhaustedFingerprint = batch.Fingerprint
			}
			if err := d.UpsertSeasonBatch(batch); err != nil {
				t.Fatal(err)
			}
			next, err := w.evaluateSeasonIntro(&b, cfg, jobs[1:], now.Add(100*time.Second))
			if err != nil || next.batch == nil {
				t.Fatalf("second decision: %v", err)
			}
			if exhausted && (!next.noMatch || next.batch.Attempts != 3) {
				t.Fatalf("switching episodes cleared unchanged season budget: attempts=%d noMatch=%v", next.batch.Attempts, next.noMatch)
			}
			if !exhausted && (!next.ready || next.batch.MaxWaitUntil != batch.MaxWaitUntil) {
				t.Fatalf("past max wait, ready=%v deadline shifted %ds", next.ready, next.batch.MaxWaitUntil-batch.MaxWaitUntil)
			}
		})
	}
}

func TestFLIX117AlreadyVerifiedSibling(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
	a := makeEpisode("Series", "1", "Example", 1, 1, "s1", "intro")
	b := makeEpisode("Series", "2", "Example", 1, 2, "s1")
	w, d := newTestWorker(t, newCoordAdapter(a, b), cfg)
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{a, b}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	old := slog.Default()
	defer slog.SetDefault(old)
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, nil)))
	res := db.AnalysisReservation{ServerID: w.rec.ID, ItemKey: a.Key, Library: a.Library, SeasonKey: a.SeasonKey, Capability: "intro", SubjectKind: "season"}
	w.finishSeasonIntroReservation(t.Context(), cfg, &res, nil, nil, "", time.Now().Unix(), reservationDiag{})
	if !strings.Contains(out.String(), `"outcome":"no_activity"`) {
		t.Fatalf("unchanged sibling, no activity, no new evidence: %s", out.String())
	}
}

func TestFLIX117QuietWindowBurstAndLegacyBatchRecovery(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.MaxAttempts = 3
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
	a := makeEpisode("Series", "1", "Example", 1, 1, "s1", "intro")
	b := makeEpisode("Series", "2", "Example", 1, 2, "s1", "intro")
	w, d := newTestWorker(t, newCoordAdapter(a, b), cfg)
	w.seasonQuietWindow = 20 * time.Second
	w.seasonMaxWait = 90 * time.Second
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{a, b}); err != nil {
		t.Fatal(err)
	}
	ja := db.UploadJob{ItemKey: a.Key, Library: a.Library, Path: a.FileParts[0].Path, Identity: "id-a", Status: "waiting_scan", Kind: "upload", Bytes: a.Bytes}
	jb := db.UploadJob{ItemKey: b.Key, Library: b.Library, Path: b.FileParts[0].Path, Identity: "id-b", Status: "waiting_scan", Kind: "upload", Bytes: b.Bytes}
	_, _ = d.AddUpload(w.rec.ID, ja)
	_, _ = d.AddUpload(w.rec.ID, jb)

	// 1. Alternating A and B every 5 seconds with unchanged files must become eligible at 20s quiet window.
	t0 := time.Unix(1700000000, 0)
	dec0, err := w.evaluateSeasonIntro(&a, cfg, []db.UploadJob{ja}, t0)
	if err != nil || dec0.ready {
		t.Fatalf("expected initial quiet deferral, dec=%+v err=%v", dec0, err)
	}
	for sec := 5; sec <= 15; sec += 5 {
		ep, j := &b, jb
		if (sec/5)%2 == 0 {
			ep, j = &a, ja
		}
		dec, err := w.evaluateSeasonIntro(ep, cfg, []db.UploadJob{j}, t0.Add(time.Duration(sec)*time.Second))
		if err != nil || dec.ready || dec.batch.MaxWaitUntil != dec0.batch.MaxWaitUntil {
			t.Fatalf("at +%ds expected unchanged deferral & fixed maxWait: dec=%+v err=%v", sec, dec, err)
		}
	}
	dec20, err := w.evaluateSeasonIntro(&b, cfg, []db.UploadJob{jb}, t0.Add(20*time.Second))
	if err != nil || !dec20.ready {
		t.Fatalf("expected unchanged season eligible after 20s quiet window, got dec=%+v err=%v", dec20, err)
	}

	// 2. Legacy stale batch with single-member fingerprint recovers automatically without wiping budget/exhaustion.
	legacyFP := seasonFingerprint([]db.MediaItem{a, b}, []db.UploadJob{ja})
	stale := db.SeasonAnalysisBatch{
		ServerID: w.rec.ID, Library: "Series", SeasonKey: "s1",
		Fingerprint: legacyFP, FirstSeenAt: t0.Unix() - 500, LastChangeAt: t0.Unix() - 500,
		QuietUntil: t0.Unix() - 480, MaxWaitUntil: t0.Unix() - 410,
		Attempts: 3, LastRequestedAt: t0.Unix() - 300,
		Exhausted: true, ExhaustedFingerprint: legacyFP, LastError: "never_started: test",
	}
	if err := d.UpsertSeasonBatch(stale); err != nil {
		t.Fatal(err)
	}
	// Restart worker and evaluate from sibling b: must preserve Exhausted=true and Attempts=3!
	w2 := newServerWorker(d, w.rec, newCoordAdapter(a, b))
	w2.seasonQuietWindow = 20 * time.Second
	w2.seasonMaxWait = 90 * time.Second
	recDec, err := w2.evaluateSeasonIntro(&b, cfg, []db.UploadJob{jb}, t0.Add(30*time.Second))
	if err != nil || !recDec.noMatch || recDec.batch.Attempts != 3 || !recDec.batch.Exhausted {
		t.Fatalf("legacy single-member batch must recover preserving exhaustion & budget, got dec=%+v err=%v", recDec, err)
	}
}

func TestFLIX117NineVerifiedTwoMissingAndPartialProgress(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
	var eps []db.MediaItem
	var baseline []db.SeasonMemberBaseline
	for i := 1; i <= 11; i++ {
		var miss []string
		if i > 9 {
			miss = []string{"intro"}
		}
		ep := makeEpisode("Series", fmt.Sprint(i), "Show", 2, i, "s2", miss...)
		eps = append(eps, ep)
		baseline = append(baseline, db.SeasonMemberBaseline{
			ItemKey: ep.Key, RatingKey: ep.RatingKey, MissingIntro: i > 9, PartKeys: []string{ep.FileParts[0].Key},
		})
	}
	ad := newCoordAdapter(eps...)
	w, d := newTestWorker(t, ad, cfg)
	if err := d.UpsertItems(w.rec.ID, eps); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	old := slog.Default()
	defer slog.SetDefault(old)
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, nil)))

	// 1. Unchanged 9-verified, 2-missing season with no activity -> newly_verified=0, outcome=no_activity.
	res := db.AnalysisReservation{
		ServerID: w.rec.ID, OperationID: "op-9-2", ItemKey: eps[9].Key, Library: "Series",
		SeasonKey: "s2", Capability: "intro", SubjectKind: "season", Baseline: baseline,
	}
	w.finishSeasonIntroReservation(t.Context(), cfg, &res, nil, nil, "", time.Now().Unix(), reservationDiag{})
	log1 := out.String()
	if !strings.Contains(log1, `"already_verified":9`) || !strings.Contains(log1, `"newly_verified":0`) || !strings.Contains(log1, `"remaining_missing":2`) || !strings.Contains(log1, `"outcome":"no_activity"`) {
		t.Fatalf("unexpected 9-verified/2-missing log: %s", log1)
	}

	// 2. Partial progress (episode 10 gains intro, episode 11 still missing) with no observed activity:
	// reports newly_verified=1, already_verified=9, remaining_missing=1, metadata_progress=partial, outcome=no_activity.
	out.Reset()
	ad.setMissing("10", nil)
	w.finishSeasonIntroReservation(t.Context(), cfg, &res, nil, nil, "", time.Now().Unix(), reservationDiag{})
	log2 := out.String()
	if !strings.Contains(log2, `"already_verified":9`) || !strings.Contains(log2, `"newly_verified":1`) || !strings.Contains(log2, `"remaining_missing":1`) || !strings.Contains(log2, `"metadata_progress":"partial"`) || !strings.Contains(log2, `"outcome":"no_activity"`) {
		t.Fatalf("unexpected partial-progress log: %s", log2)
	}
}

func TestFLIX118SiblingUploadDoesNotResetIntroBudget(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.MaxAttempts = 3
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
	a := makeEpisode("Series", "1", "Example", 1, 1, "s1", "intro")
	b := makeEpisode("Series", "2", "Example", 1, 2, "s1")
	w, d := newTestWorker(t, newCoordAdapter(a, b), cfg)
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{a, b}); err != nil {
		t.Fatal(err)
	}
	for _, ep := range []db.MediaItem{a, b} {
		j := db.UploadJob{ItemKey: ep.Key, Path: ep.FileParts[0].Path, Identity: "id-" + ep.Key, Kind: "upload", Status: "waiting_scan", Bytes: ep.Bytes, Library: ep.Library}
		if ok, err := d.AddUpload(w.rec.ID, j); err != nil || !ok {
			t.Fatalf("add %v %v", ok, err)
		}
	}
	ja, err := d.UploadsForScan(w.rec.ID, a.Key)
	if err != nil || len(ja) != 1 {
		t.Fatal(err)
	}
	jb, err := d.UploadsForScan(w.rec.ID, b.Key)
	if err != nil || len(jb) != 1 {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	dec, err := w.evaluateSeasonIntro(&a, cfg, ja, now)
	if err != nil || dec.batch == nil {
		t.Fatal(err)
	}
	batch := *dec.batch
	batch.Exhausted = true
	batch.ExhaustedFingerprint = batch.Fingerprint
	batch.Attempts = 3
	batch.LastRequestedAt = now.Unix() + 100
	if err := d.UpsertSeasonBatch(batch); err != nil {
		t.Fatal(err)
	}
	if err := d.SetUploadScanReady(w.rec.ID, jb[0].ID, b.FileParts[0].Key); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"uploading", "uploaded"} {
		if err := d.UpdateUpload(w.rec.ID, jb[0].ID, state, "", 0); err != nil {
			t.Fatal(err)
		}
		next, err := w.evaluateSeasonIntro(&a, cfg, ja, now.Add(200*time.Second))
		if err != nil || next.batch == nil {
			t.Fatal(err)
		}
		if !next.noMatch || next.batch.Attempts != 3 {
			t.Fatalf("unchanged Plex parts after sibling %s: attempts=%d noMatch=%v", state, next.batch.Attempts, next.noMatch)
		}
	}
}

func TestFLIX121SeasonIntroEdgeCases(t *testing.T) {
	var chapterGets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/library/metadata/1": // previously missing chapters -> must STAY missing chapters!
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","parentRatingKey":"200","type":"episode","title":"Ep1","duration":1000,"Media":[{"id":21,"Part":[{"key":"p1","id":1,"size":5,"file":"/ep1.mp4"}]}],"Marker":[{"type":"intro","startTimeOffset":100,"endTimeOffset":300}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"}]}]}}`)
		case "/library/metadata/2": // changed part key -> must NOT preserve chapters!
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"2","parentRatingKey":"200","type":"episode","title":"Ep2","duration":1000,"Media":[{"id":22,"Part":[{"key":"p2-new","id":2,"size":5,"file":"/ep2.mp4"}]}],"Marker":[{"type":"intro","startTimeOffset":100,"endTimeOffset":300}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"}]}]}}`)
		case "/library/metadata/3": // intro still absent, chapters previously verified -> preserve chapters, keep intro missing
			fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"3","parentRatingKey":"200","type":"episode","title":"Ep3","Media":[{"id":23,"Part":[{"key":"p3","id":3,"size":5,"file":"/ep3.mp4"}]}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"}]}]}}`)
		case "/library/metadata/4": // inspection fails (500) -> keep prior state
			w.WriteHeader(http.StatusInternalServerError)
		default:
			if strings.Contains(r.URL.Path, "chapterImages") {
				chapterGets.Add(1)
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "chapters"}}
	w, d := newTestWorker(t, plex.NewClient(srv.URL, "test", false), cfg)
	defer w.cancel()

	items := []db.MediaItem{
		{Key: "Series:1", RatingKey: "1", SeasonKey: "200", Title: "Ep1", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"intro", "chapters"}, FileParts: []db.MediaFilePart{{Key: "p1", Path: "/ep1.mp4", Size: 5}}},
		{Key: "Series:2", RatingKey: "2", SeasonKey: "200", Title: "Ep2", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"intro"}, FileParts: []db.MediaFilePart{{Key: "p2-old", Path: "/ep2.mp4", Size: 5}}},
		{Key: "Series:3", RatingKey: "3", SeasonKey: "200", Title: "Ep3", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"intro"}, FileParts: []db.MediaFilePart{{Key: "p3", Path: "/ep3.mp4", Size: 5}}},
		{Key: "Series:4", RatingKey: "4", SeasonKey: "200", Title: "Ep4", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"intro"}, FileParts: []db.MediaFilePart{{Key: "p4", Path: "/ep4.mp4", Size: 5}}},
	}
	if err := d.UpsertItems(w.rec.ID, items); err != nil {
		t.Fatal(err)
	}
	res := &db.AnalysisReservation{
		OperationID: "op-season-200",
		ServerID:    w.rec.ID,
		ItemKey:     "Series:1",
		RatingKey:   "1",
		Library:     "Series",
		SeasonKey:   "200",
		Capability:  "intro",
		StartedAt:   time.Now().Unix() - 5,
		SubmittedAt: time.Now().Unix() - 10,
		Baseline: []db.SeasonMemberBaseline{
			{ItemKey: "Series:1", RatingKey: "1", MissingIntro: true, Parts: items[0].FileParts},
			{ItemKey: "Series:2", RatingKey: "2", MissingIntro: true, Parts: items[1].FileParts},
			{ItemKey: "Series:3", RatingKey: "3", MissingIntro: true, Parts: items[2].FileParts},
			{ItemKey: "Series:4", RatingKey: "4", MissingIntro: true, Parts: items[3].FileParts},
		},
	}
	w.finishSeasonIntroReservation(t.Context(), cfg, res, nil, nil, "", time.Now().Unix(), reservationDiag{})
	if chapterGets.Load() != 0 {
		t.Fatalf("expected 0 chapter GETs during intro polling, got %d", chapterGets.Load())
	}

	got1, _ := d.GetItem(w.rec.ID, "Series:1")
	if !slices.Equal(got1.Missing, []string{"chapters"}) {
		t.Fatalf("Ep1 previously missing chapters must remain missing chapters, got %v", got1.Missing)
	}
	got2, _ := d.GetItem(w.rec.ID, "Series:2")
	if got2.Status != "retry" {
		t.Fatalf("Ep2 changed part must be marked retry for fresh inspection, got status=%s", got2.Status)
	}
	got3, _ := d.GetItem(w.rec.ID, "Series:3")
	if !slices.Equal(got3.Missing, []string{"intro"}) {
		t.Fatalf("Ep3 still missing intro must preserve verified chapters, got %v", got3.Missing)
	}
	got4, _ := d.GetItem(w.rec.ID, "Series:4")
	if !slices.Equal(got4.Missing, []string{"intro"}) {
		t.Fatalf("Ep4 failed inspection must preserve prior missing list, got %v", got4.Missing)
	}

	// Catalog refresh with changed part size must NOT preserve chapters.
	changed := []db.MediaItem{{
		Key:                  "Series:3",
		RatingKey:            "3",
		Library:              "Series",
		Kind:                 "episode",
		HasChapterBoundaries: true,
		FileParts:            []db.MediaFilePart{{Key: "p3", Path: "/ep3.mp4", Size: 99}},
		Missing:              []string{"chapters", "intro"},
	}}
	d.ApplyChapterEvidence(w.rec.ID, changed)
	if !slices.Contains(changed[0].Missing, "chapters") {
		t.Fatalf("catalog refresh with changed part size must require fresh chapter verification, got %v", changed[0].Missing)
	}
}

type delayed122 struct {
	*coordAdapter
	polls []time.Duration
}

func (a *delayed122) Activities(context.Context) ([]media.ActivityInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.calls) == 0 {
		return nil, nil
	}
	elapsed := time.Since(a.calls[0].at)
	a.polls = append(a.polls, elapsed.Round(time.Millisecond))
	if elapsed >= 300*time.Millisecond && elapsed < 2800*time.Millisecond {
		return []media.ActivityInfo{{Type: "media.generate.intros", Title: "Detecting intros", Subtitle: "Charmed S01"}}, nil
	}
	return nil, nil
}

func TestFLIX122DelayedIntroLoop(t *testing.T) {
	for _, delay := range []int{0, 5, 15} {
		t.Run(fmt.Sprintf("delay=%d", delay), func(t *testing.T) {
			ep := makeEpisode("Series", "417698", "Charmed", 1, 14, "417684", "intro")
			ad := &delayed122{coordAdapter: newCoordAdapter(ep)}
			cfg := config.DefaultScannerConfig()
			cfg.CatalogRefreshMinutes = 0
			cfg.EnabledLibraries = []string{"Series"}
			cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
			cfg.InterItemDelaySeconds = delay
			cfg.Paused = false
			w, d := newTestWorker(t, ad, cfg)
			w.refreshReq = false
			w.seasonQuietWindow = 0
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{ep}); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { w.scanLoop(); close(done) }()
			defer func() { w.cancel(); <-done }()
			for i := 0; i < 115; i++ {
				time.Sleep(50 * time.Millisecond)
				res, err := d.GetAnalysisReservation(w.rec.ID)
				if err != nil {
					t.Fatal(err)
				}
				if res != nil && res.StartedAt > 0 {
					return
				}
			}
			ad.mu.Lock()
			defer ad.mu.Unlock()
			t.Fatalf("missed delayed intro, dispatches=%d, activity samples after dispatch=%v", len(ad.calls), ad.polls)
		})
	}
}

func TestFLIX122IntroPreservesOtherCaps(t *testing.T) {
	var chapterGets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/library/metadata/10", "/library/metadata/11":
			rk := r.URL.Path[len("/library/metadata/"):]
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":%q,"parentRatingKey":"100","type":"episode","title":"Ep","duration":1000,"Media":[{"id":22,"Part":[{"key":"p%s","id":55,"size":5,"file":"/ep%s.mp4"}]}],"Marker":[{"type":"intro","startTimeOffset":100,"endTimeOffset":300}],"Chapter":[{"id":1,"index":1,"filter":"thumb=1"}]}]}}`, rk, rk, rk)
		case "/library/media/22/chapterImages/1":
			chapterGets.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			fmt.Fprint(w, `{"MediaContainer":{}}`)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "chapters", "credits"}}
	w, d := newTestWorker(t, plex.NewClient(srv.URL, "test", false), cfg)
	defer w.cancel()

	items := []db.MediaItem{
		{Key: "Series:10", RatingKey: "10", SeasonKey: "100", Title: "Ep 1", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"intro"}, FileParts: []db.MediaFilePart{{Key: "p10", Path: "/ep10.mp4", Size: 5}}},
		{Key: "Series:11", RatingKey: "11", SeasonKey: "100", Title: "Ep 2", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"intro"}, FileParts: []db.MediaFilePart{{Key: "p11", Path: "/ep11.mp4", Size: 5}}},
	}
	if err := d.UpsertItems(w.rec.ID, items); err != nil {
		t.Fatal(err)
	}
	res := &db.AnalysisReservation{
		OperationID: "op-season-100",
		ServerID:    w.rec.ID,
		ItemKey:     "Series:10",
		RatingKey:   "10",
		Library:     "Series",
		SeasonKey:   "100",
		Capability:  "intro",
		StartedAt:   time.Now().Unix() - 5,
		SubmittedAt: time.Now().Unix() - 10,
		Baseline: []db.SeasonMemberBaseline{
			{ItemKey: "Series:10", RatingKey: "10", MissingIntro: true, Parts: items[0].FileParts},
			{ItemKey: "Series:11", RatingKey: "11", MissingIntro: true, Parts: items[1].FileParts},
		},
	}
	w.finishSeasonIntroReservation(t.Context(), cfg, res, nil, nil, "", time.Now().Unix(), reservationDiag{})
	if chapterGets.Load() != 0 {
		t.Fatalf("intro-only season polling made %d chapter image requests, want 0", chapterGets.Load())
	}

	for _, item := range items {
		got, err := d.GetItem(w.rec.ID, item.Key)
		if err != nil || got == nil {
			t.Fatal(err)
		}
		if len(got.Missing) != 0 {
			t.Errorf("%s after intro-only reconciliation: status=%s missing=%v", got.Key, got.Status, got.Missing)
		}
	}
}

func TestFLIX123SeasonChangedSibling(t *testing.T) {
	for _, mode := range []string{"unchanged", "size", "path", "part"} {
		t.Run(mode, func(t *testing.T) {
			main := makeEpisode("Series", "1", "Show", 1, 1, "100", "intro")
			old := makeEpisode("Series", "2", "Show", 1, 2, "100", "intro", "credits")
			old.FileParts = []db.MediaFilePart{{Key: "p2", Path: "/original.mp4", Size: 10}}
			after := old
			after.FileParts = []db.MediaFilePart{old.FileParts[0]}
			after.Missing = nil
			switch mode {
			case "size":
				after.FileParts[0].Size++
			case "path":
				after.FileParts[0].Path = "/replacement.mp4"
			case "part":
				after.FileParts[0].Key = "new"
			}
			cfg := config.DefaultScannerConfig()
			cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "credits"}}
			w, d := newTestWorker(t, newCoordAdapter(main, after), cfg)
			defer w.cancel()
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{main, old}); err != nil {
				t.Fatal(err)
			}
			r := &db.AnalysisReservation{OperationID: "season", ServerID: w.rec.ID, ItemKey: main.Key, RatingKey: "1", Library: "Series", SeasonKey: "100", Capability: "intro", StartedAt: time.Now().Unix() - 2, SubmittedAt: time.Now().Unix() - 3, Baseline: []db.SeasonMemberBaseline{{ItemKey: old.Key, RatingKey: "2", PartKeys: []string{"p2"}, MissingIntro: true}}}
			w.finishSeasonIntroReservation(t.Context(), cfg, r, nil, nil, "", time.Now().Unix(), reservationDiag{})
			got, err := d.GetItem(w.rec.ID, old.Key)
			if err != nil || got == nil {
				t.Fatal(err)
			}
			if mode == "unchanged" {
				if len(got.Missing) != 1 || got.Missing[0] != "credits" {
					t.Fatal(got.Missing)
				}
				return
			}
			if got.Status != "retry" {
				t.Fatalf("changed sibling requires fresh inspection, got status=%s missing=%v", got.Status, got.Missing)
			}
		})
	}
}

func TestFLIX124Season(t *testing.T) {
	for _, mode := range []string{"unchanged", "no-parts", "no-baseline", "catalog-changed"} {
		t.Run(mode, func(t *testing.T) {
			main := makeEpisode("Series", "1", "Show", 1, 1, "100", "intro")
			old := makeEpisode("Series", "2", "Show", 1, 2, "100", "intro", "credits")
			old.FileParts = []db.MediaFilePart{{Key: "p2", Path: "/original.mp4", Size: 10}}
			after := old
			after.FileParts = []db.MediaFilePart{old.FileParts[0]}
			after.Missing = nil
			switch mode {
			case "no-parts":
				old.FileParts = nil
				after.FileParts = nil
			case "catalog-changed":
				after.FileParts[0].Size++

			}
			cfg := config.DefaultScannerConfig()
			cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "credits"}}
			w, d := newTestWorker(t, newCoordAdapter(main, after), cfg)
			defer w.cancel()
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{main, old}); err != nil {
				t.Fatal(err)
			}
			r := &db.AnalysisReservation{OperationID: "season", ServerID: w.rec.ID, ItemKey: main.Key, RatingKey: "1", Library: "Series", SeasonKey: "100", Capability: "intro", StartedAt: time.Now().Unix() - 2, SubmittedAt: time.Now().Unix() - 3, Baseline: []db.SeasonMemberBaseline{{ItemKey: old.Key, RatingKey: "2", PartKeys: []string{"p2"}, MissingIntro: true}}}
			if mode == "no-baseline" {
				r.Baseline = nil
			}
			if mode == "no-parts" {
				r.Baseline[0].PartKeys = nil
			}
			if mode == "catalog-changed" {
				r.Baseline[0].Parts = old.FileParts
				old.FileParts = after.FileParts
				if e := d.UpsertItems(w.rec.ID, []db.MediaItem{old}); e != nil {
					t.Fatal(e)
				}
			}
			w.finishSeasonIntroReservation(t.Context(), cfg, r, nil, nil, "", time.Now().Unix(), reservationDiag{})
			got, err := d.GetItem(w.rec.ID, old.Key)
			if err != nil || got == nil {
				t.Fatal(err)
			}
			if mode == "unchanged" {
				if len(got.Missing) != 1 || got.Missing[0] != "credits" {
					t.Fatal(got.Missing)
				}
				return
			}
			if got.Status != "retry" {
				t.Fatalf("changed sibling requires fresh inspection, got status=%s missing=%v", got.Status, got.Missing)
			}
		})
	}
}

func TestFLIXSeasonBoundary(t *testing.T) {
	e := makeEpisode("Series", "14", "Example", 10, 14, "s10", "intro")
	e.ParentTitle = "Staffel 10"
	r := &db.AnalysisReservation{Capability: "intro", SubjectKind: "season", SeasonKey: "s10"}
	for _, sub := range []string{"Example S100", "Example S101 E02", "Example S10x", "Example2 S10", "Other S10", ""} {
		if activityMatchesReservation(media.ActivityInfo{Type: "media.generate.intros", Subtitle: sub}, r, &e) {
			t.Errorf("season 10 accepted %q", sub)
		}
	}
	for _, sub := range []string{"Example S10", "Example S10 E14", "Example S10 E02", "Example Season 10", "Example — Staffel 10"} {
		if !activityMatchesReservation(media.ActivityInfo{Type: "media.generate.intros", Subtitle: sub}, r, &e) {
			t.Errorf("season 10 rejected valid subject %q", sub)
		}
	}
	// Specials (season 0)
	sp := makeEpisode("Series", "15", "Example", 0, 1, "s0", "intro")
	sp.ParentTitle = "Specials"
	rsp := &db.AnalysisReservation{Capability: "intro", SubjectKind: "season", SeasonKey: "s0"}
	if !activityMatchesReservation(media.ActivityInfo{Type: "media.generate.intros", Subtitle: "Example Specials"}, rsp, &sp) {
		t.Error("specials rejected Example Specials")
	}
	if !activityMatchesReservation(media.ActivityInfo{Type: "media.generate.intros", Subtitle: "Example S00 E01"}, rsp, &sp) {
		t.Error("specials rejected Example S00 E01")
	}
}
