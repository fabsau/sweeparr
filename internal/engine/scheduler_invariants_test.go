package engine

import (
	"bytes"
	"fmt"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
	"github.com/fabsau/sweeparr/internal/media/plex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFLIX116RemainingWork(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"credits", "previews"}}
	cfg.MaxAttempts = 3
	item := db.MediaItem{Key: "Series:2", RatingKey: "2", Library: "Series", Kind: "episode", Title: "Test", Status: "pending", Missing: []string{"credits", "previews"}, FileParts: []db.MediaFilePart{{Key: "p", Size: 100}}}
	w, d := newTestWorker(t, newCoordAdapter(item), cfg)
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	version := analysisVersion(&item, nil)
	p := db.AnalysisProgress{Version: version, Caps: map[string]db.CapabilityAttempt{"credits": {Attempts: 3, Requested: time.Now().Unix()}}}
	if err := d.SaveAnalysisProgress(w.rec.ID, item.Key, p); err != nil {
		t.Fatal(err)
	}
	res := db.AnalysisReservation{ServerID: w.rec.ID, OperationID: "credits-3", Provider: "plex", Capability: "credits", ItemKey: item.Key, Library: item.Library, RatingKey: item.RatingKey, PartKey: "p", FileVersion: version, Attempt: 3, Lifecycle: "submitted", StartDeadlineAt: 1}
	if ok, _, err := d.ReserveAnalysisSlot(res); err != nil || !ok {
		t.Fatal(err)
	}
	w.reconcileReservation(t.Context(), cfg)
	got, err := d.GetItem(w.rec.ID, item.Key)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if got.Status == "exhausted" || got.Status == "complete" {
		t.Errorf("credits made entire item %s with previews unattempted", got.Status)
	}
}

func TestFLIX116DeferredPublicationPriority(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Series"}
	w, d := newTestWorker(t, newCoordAdapter(), cfg)
	for _, key := range []string{"older", "published"} {
		item := db.MediaItem{Key: key, RatingKey: key, Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"previews"}}
		if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
			t.Fatal(err)
		}
		if ok, err := d.AddUpload(w.rec.ID, db.UploadJob{ItemKey: key, Status: "waiting_scan", Path: "/" + key, Identity: "id", Library: "Series"}); !ok || err != nil {
			t.Fatal(err)
		}
	}
	p := db.AnalysisProgress{Version: "v", Caps: map[string]db.CapabilityAttempt{"previews": {PublishedAt: 1, PublishedJobID: "job", PublishedPartKey: "p", PublishedIdentity: "id", PublishedFilePath: "/published"}}}
	if err := d.SaveAnalysisProgress(w.rec.ID, "published", p); err != nil {
		t.Fatal(err)
	}
	for _, message := range []string{"awaiting_publication: awaiting Plex index recognition", "Plex already processing media. Waiting to request previews"} {
		if err := d.MarkItemResult(w.rec.ID, "published", "pending", 0, 2, message, []string{"previews"}); err != nil {
			t.Fatal(err)
		}
		got, err := d.PickNextItem(w.rec.ID, cfg)
		if err != nil || got == nil {
			t.Fatal("no selection", err)
		}
		if got.Key != "published" {
			t.Errorf("overdue publication lost priority with message %q, selected %s", message, got.Key)
		}
	}
}

func TestFLIX116BoundedFairnessNinePublicationsAndCompetingRetries(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Series"}
	w, d := newTestWorker(t, newCoordAdapter(), cfg)

	// Seed 9 overdue published items with overwritten Plex-busy display text + 3 competing retries.
	for i := 1; i <= 9; i++ {
		key := fmt.Sprintf("Series:pub-%d", i)
		item := db.MediaItem{Key: key, RatingKey: fmt.Sprintf("pub-%d", i), Library: "Series", Kind: "episode", Title: key, Status: "pending", Missing: []string{"previews"}, AddedAt: int64(1000 + i)}
		_ = d.UpsertItems(w.rec.ID, []db.MediaItem{item})
		_ = d.MarkItemResult(w.rec.ID, key, "pending", 0, int64(10+i), "Plex already processing media. Waiting to request previews", []string{"previews"})
		_ = d.SaveAnalysisProgress(w.rec.ID, key, db.AnalysisProgress{
			Version: "v",
			Caps:    map[string]db.CapabilityAttempt{"previews": {PublishedAt: 100, PublishedJobID: "j", PublishedPartKey: "p", PublishedIdentity: "id", PublishedFilePath: "/" + key}},
		})
	}
	for i := 1; i <= 3; i++ {
		key := fmt.Sprintf("Series:retry-%d", i)
		item := db.MediaItem{Key: key, RatingKey: fmt.Sprintf("retry-%d", i), Library: "Series", Kind: "episode", Title: key, Status: "retry", Missing: []string{"credits"}, AddedAt: int64(500 + i)}
		_ = d.UpsertItems(w.rec.ID, []db.MediaItem{item})
		_ = d.MarkItemResult(w.rec.ID, key, "retry", 1, int64(1+i), "credits retry", []string{"credits"})
	}

	// Simulate strict alternation: verify every class gets served 1:1 and all 9 publications
	// are visited within at most 2*9 = 18 picks without starving competing retries.
	prefer := "publication"
	seenPub := map[string]bool{}
	seenScan := map[string]bool{}
	prevClass := ""
	for step := 0; step < 18; step++ {
		it, cls, err := d.PickNextItemForClass(w.rec.ID, cfg, prefer)
		if err != nil || it == nil {
			t.Fatalf("step %d: pick failed: it=%v err=%v", step, it, err)
		}
		if prevClass != "" && cls == prevClass {
			t.Fatalf("step %d: expected strict alternation between classes, got %q twice in a row", step, cls)
		}
		prevClass = cls
		if cls == "publication" {
			seenPub[it.Key] = true
			// Push its next_retry_at forward to simulate deferred recheck so FIFO advances.
			_ = d.MarkItemResult(w.rec.ID, it.Key, "pending", 0, time.Now().Unix()+900, "Plex already processing media", it.Missing)
			prefer = "scan"
		} else {
			seenScan[it.Key] = true
			// Simulate competing retry staying immediately due with updated timestamp.
			_ = d.MarkItemResult(w.rec.ID, it.Key, "retry", 1, int64(100+step), "credits retry", it.Missing)
			prefer = "publication"
		}
	}
	if len(seenPub) != 9 {
		t.Fatalf("expected all 9 overdue publications visited within 18 alternating picks, got %d", len(seenPub))
	}
	if len(seenScan) != 3 {
		t.Fatalf("expected all 3 competing retries served without starvation, got %d", len(seenScan))
	}
}

func TestFLIX118DownloadIsNotAnalysis(t *testing.T) {
	ep := makeEpisode("Series", "101", "Example", 1, 1, "s1", "intro")
	ep.Title = "Replicants"
	ad := &mockMediaAdapter{activities: []media.ActivityInfo{{Type: "media.download", Title: "Media download", Subtitle: ep.Title, Progress: 66}}}
	w, d := newTestWorker(t, ad, config.DefaultScannerConfig())
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{ep}); err != nil {
		t.Fatal(err)
	}
	w.pollTelemetry()
	got, err := d.GetItem(w.rec.ID, ep.Key)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if got.Status != "pending" || w.externalActiveItem != nil {
		t.Fatalf("download incorrectly reported as analysis: status=%s external=%v", got.Status, w.externalActiveItem != nil)
	}
}

func TestFLIX118NoFourthDispatchAfterUploadPruneAndReplacementFollowUp(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.MaxAttempts = 3
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
	a := makeEpisode("Series", "1", "Example", 1, 1, "s1", "intro")
	b := makeEpisode("Series", "2", "Example", 1, 2, "s1")
	ad := newCoordAdapter(a, b)
	w, d := newTestWorker(t, ad, cfg)
	w.seasonQuietWindow = 0
	w.startDeadline = 0
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{a, b}); err != nil {
		t.Fatal(err)
	}
	ja := db.UploadJob{ItemKey: a.Key, Path: a.FileParts[0].Path, Identity: "id-a", Kind: "upload", Status: "waiting_scan", Bytes: a.Bytes, Library: a.Library}
	jb := db.UploadJob{ItemKey: b.Key, Path: b.FileParts[0].Path, Identity: "id-b", Kind: "upload", Status: "waiting_scan", Bytes: b.Bytes, Library: b.Library}
	_, _ = d.AddUpload(w.rec.ID, ja)
	_, _ = d.AddUpload(w.rec.ID, jb)

	// Exhaust 3 intro attempts on the season.
	for attempt := 1; attempt <= 3; attempt++ {
		if batch, _ := d.GetSeasonBatch(w.rec.ID, "Series", "s1"); batch != nil {
			batch.NextRetryAt = 0
			_ = d.UpsertSeasonBatch(*batch)
		}
		w.processItem(&a, cfg)
		if res, _ := d.GetAnalysisReservation(w.rec.ID); res != nil {
			res.StartDeadlineAt = 1
			_ = d.UpdateAnalysisReservation(*res)
			w.reconcileReservation(t.Context(), cfg)
		}
	}
	if ad.callCount() != 3 {
		t.Fatalf("expected exactly 3 intro attempts before exhaustion, got %d", ad.callCount())
	}

	// Sibling B completes upload, history is cleared/pruned, worker restarts: zero 4th request!
	jbRows, _ := d.UploadsForScan(w.rec.ID, b.Key)
	_ = d.SetUploadScanReady(w.rec.ID, jbRows[0].ID, b.FileParts[0].Key)
	_ = d.UpdateUpload(w.rec.ID, jbRows[0].ID, "uploaded", "", 0)
	_ = d.ClearActivityHistory(w.rec.ID)

	w2 := newServerWorker(d, w.rec, ad)
	w2.seasonQuietWindow = 0
	w2.startDeadline = 0
	gotA, _ := d.GetItem(w.rec.ID, a.Key)
	w2.processItem(gotA, cfg)
	if ad.callCount() != 3 {
		t.Fatalf("sibling upload/prune/restart triggered 4th intro dispatch: calls=%d", ad.callCount())
	}

	// Genuine equal-size replacement at the same path via ReconcileVersion invalidates exhaustion.
	if err := d.ReconcileVersion(w.rec.ID, db.UploadJob{ItemKey: a.Key, Path: a.FileParts[0].Path, Identity: "id-a-v2", Bytes: a.Bytes}); err != nil {
		t.Fatal(err)
	}
	gotA, _ = d.GetItem(w.rec.ID, a.Key)
	w2.processItem(gotA, cfg)
	if ad.callCount() != 4 {
		t.Fatalf("genuine equal-size replacement must permit a fresh intro attempt, calls=%d", ad.callCount())
	}
}

func TestFLIX118DownloadMixedWithExternalAnalysisAndPausedStream(t *testing.T) {
	epDownload := makeEpisode("Series", "101", "The Bear", 3, 1, "s3", "intro")
	epDownload.Title = "Replicants"
	epAnalysis := makeEpisode("Series", "102", "The Bear", 3, 2, "s3", "credits")
	epAnalysis.Title = "Next Episode"

	ad := &mockMediaAdapter{
		activities: []media.ActivityInfo{
			{Type: "media.download", Title: "Media download", Subtitle: epDownload.Title, Progress: 66},
		},
	}
	cfg := config.DefaultScannerConfig()
	cfg.PauseOnActiveStreams = true
	w, d := newTestWorker(t, ad, cfg)
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{epDownload, epAnalysis}); err != nil {
		t.Fatal(err)
	}
	// Mark epDownload as retry with explicit retry deadline to verify download leaves it intact.
	_ = d.MarkItemResult(w.rec.ID, epDownload.Key, "retry", 2, 1799999999, "credits retry", epDownload.Missing)

	// 1. Download alone while stream is active: must NOT mark active, must keep retry state,
	// and Status() must report zero active analysis (current_item == nil) while keeping activity visible.
	w.setDaemon("paused_streams", "Paused: 1 active stream(s)")
	w.pollTelemetry()
	gotDL, _ := d.GetItem(w.rec.ID, epDownload.Key)
	if gotDL.Status != "retry" || gotDL.Attempts != 2 || gotDL.NextRetryAt != 1799999999 {
		t.Fatalf("download mutated retry item state: %+v", gotDL)
	}
	if w.externalActiveItem != nil {
		t.Fatalf("download must not populate externalActiveItem: %+v", w.externalActiveItem)
	}
	st := w.GetStatus()
	if daemon, ok := st["daemon"].(map[string]any); ok {
		if daemon["current_item"] != (*db.MediaItem)(nil) && daemon["current_item"] != nil {
			t.Fatalf("paused stream with download only must have nil current_item, got %+v", daemon["current_item"])
		}
		if daemon["external_active"] == true {
			t.Fatalf("download only must not set external_active=true")
		}
		if daemon["state"] != "paused_streams" {
			t.Fatalf("expected paused_streams state, got %v", daemon["state"])
		}
	}

	// 2. Mixed download + genuine external analysis: ONLY the genuine external analysis becomes active.
	ad.activities = []media.ActivityInfo{
		{Type: "media.download", Title: "Media download", Subtitle: epDownload.Title, Progress: 70},
		{Type: "media.generate.credits", Title: "Detecting credits", Subtitle: "The Bear S03 E02", Progress: 40},
	}
	w.pollTelemetry()
	gotDL, _ = d.GetItem(w.rec.ID, epDownload.Key)
	gotAn, _ := d.GetItem(w.rec.ID, epAnalysis.Key)
	if gotDL.Status != "retry" {
		t.Fatalf("download episode must stay retry during sibling external analysis: %+v", gotDL)
	}
	if gotAn.Status != "active" || w.externalActiveItem == nil || w.externalActiveItem.Key != epAnalysis.Key {
		t.Fatalf("expected genuine external analysis to activate epAnalysis: status=%s ext=%+v", gotAn.Status, w.externalActiveItem)
	}

	// 3. External analysis disappears while download continues: externalActiveItem clears cleanly.
	ad.activities = []media.ActivityInfo{
		{Type: "media.download", Title: "Media download", Subtitle: epDownload.Title, Progress: 90},
	}
	w.pollTelemetry()
	gotAn, _ = d.GetItem(w.rec.ID, epAnalysis.Key)
	if gotAn.Status == "active" || w.externalActiveItem != nil {
		t.Fatalf("expected externalActiveItem cleared after analysis ended: status=%s ext=%+v", gotAn.Status, w.externalActiveItem)
	}
}

func TestFLIX121PartialSuccessLogClassification(t *testing.T) {
	var logBuf bytes.Buffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(oldLogger)

	// 6 episodes: ep1 & ep2 already had intro; ep3, ep4, ep5 newly verified; ep6 still missing intro.
	var items []db.MediaItem
	var afterItems []db.MediaItem
	var baseline []db.SeasonMemberBaseline
	for i := 1; i <= 6; i++ {
		rk := fmt.Sprintf("%d", i)
		key := "Series:" + rk
		origMissing := []string{"intro"}
		if i <= 2 {
			origMissing = nil
		}
		items = append(items, db.MediaItem{
			Key: key, RatingKey: rk, SeasonKey: "462473", Title: "Ep " + rk,
			Library: "Series", Kind: "episode", Status: "pending", Missing: origMissing,
			FileParts: []db.MediaFilePart{{Key: "p" + rk, Path: "/ep" + rk + ".mp4", Size: 10}},
		})
		baseline = append(baseline, db.SeasonMemberBaseline{
			ItemKey: key, PartKeys: []string{"p" + rk}, MissingIntro: i > 2,
		})
		afterMissing := []string{}
		if i == 6 {
			afterMissing = []string{"intro"}
		}
		afterItems = append(afterItems, db.MediaItem{
			Key: key, RatingKey: rk, SeasonKey: "462473", Title: "Ep " + rk,
			Library: "Series", Kind: "episode", Missing: afterMissing,
			FileParts: []db.MediaFilePart{{Key: "p" + rk, Path: "/ep" + rk + ".mp4", Size: 10}},
		})
	}
	ad := newCoordAdapter(afterItems...)
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
	w, d := newTestWorker(t, ad, cfg)
	defer w.cancel()
	if err := d.UpsertItems(w.rec.ID, items); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	res := &db.AnalysisReservation{
		OperationID: "op-partial-462473",
		ServerID:    w.rec.ID,
		ItemKey:     "Series:3",
		RatingKey:   "3",
		Library:     "Series",
		SeasonKey:   "462473",
		Capability:  "intro",
		StartedAt:   now - 5,
		SubmittedAt: now - 10,
		Baseline:    baseline,
	}
	w.finishSeasonIntroReservation(t.Context(), cfg, res, nil, nil, "", now, reservationDiag{})

	out := logBuf.String()
	for _, want := range []string{
		"already_verified=2",
		"newly_verified=3",
		"remaining_missing=1",
		"unknown_members=0",
		"metadata_progress=partial",
		"outcome=observed_partial",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in season intro reconciliation log, got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "outcome=observed_no_markers") {
		t.Fatalf("partial success must never log observed_no_markers:\n%s", out)
	}
}

func TestFLIX121ShortActivityPollingAndUnobservedDistinction(t *testing.T) {
	// 1. Bounded short-interval polling: 500ms for first 6s of submitted Plex reservation, 4s thereafter.
	base := time.Unix(1700000000, 0)
	resSubmitted := &db.AnalysisReservation{Provider: "plex", Lifecycle: "submitted", SubmittedAt: base.Unix()}
	if got := reservationPollInterval(resSubmitted, base.Add(2500*time.Millisecond)); got != 500*time.Millisecond {
		t.Fatalf("expected 500ms short poll at t=2.5s, got %v", got)
	}
	if got := reservationPollInterval(resSubmitted, base.Add(7*time.Second)); got != 4*time.Second {
		t.Fatalf("expected 4s poll after 6s window, got %v", got)
	}
	resRunning := &db.AnalysisReservation{Provider: "plex", Lifecycle: "running", SubmittedAt: base.Unix()}
	if got := reservationPollInterval(resRunning, base.Add(1*time.Second)); got != 4*time.Second {
		t.Fatalf("expected 4s poll once running, got %v", got)
	}

	// 2. 2.5-second immediate activity captured by sampleSubmittedReservation at t=0.
	ep := db.MediaItem{
		Key: "Series:417698", RatingKey: "417698", SeasonKey: "417684",
		GrandparentTitle: "Charmed", ParentTitle: "Season 1", ParentIndex: 1, ItemIndex: 14,
		Title: "Secrets and Guys", Library: "Series", Kind: "episode", Status: "pending", Missing: []string{"intro"},
		FileParts: []db.MediaFilePart{{Key: "p1", Path: "/charmed.mp4", Size: 10}},
	}
	ad := newCoordAdapter(ep)
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
	w, d := newTestWorker(t, ad, cfg)
	defer w.cancel()
	fakeNow := base
	w.nowFn = func() time.Time { return fakeNow }
	w.startDeadline = 30 * time.Second
	w.verifyGrace = 0
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{ep})

	// Immediate activity present right after HTTP 200 acceptance:
	ad.setActivities(media.ActivityInfo{Type: "media.generate.intros", Title: "Generating Intros", Subtitle: "Charmed S01 E14"})
	res25 := db.AnalysisReservation{
		OperationID: "op-25s", ServerID: w.rec.ID, Provider: "plex", Capability: "intro",
		ItemKey: ep.Key, RatingKey: ep.RatingKey, Library: ep.Library, SeasonKey: ep.SeasonKey,
		Lifecycle: "submitted", SubmittedAt: fakeNow.Unix(), StartDeadlineAt: fakeNow.Unix() + 30,
	}
	_, _, _ = d.ReserveAnalysisSlot(res25)
	w.sampleSubmittedReservation(t.Context(), &res25, &ep)
	if res25.Lifecycle != "running" || res25.StartedAt != fakeNow.Unix() {
		t.Fatalf("expected immediate sample to capture 2.5s activity, got lifecycle=%s started=%d", res25.Lifecycle, res25.StartedAt)
	}
	_ = d.ReleaseAnalysisReservation(w.rec.ID, res25.OperationID)

	// 3. Delayed activity: absent at t=0, appears at t=2s, disappears by t=4s -> captured!
	ad.setActivities()
	resDelayed := db.AnalysisReservation{
		OperationID: "op-delayed", ServerID: w.rec.ID, Provider: "plex", Capability: "intro",
		ItemKey: ep.Key, RatingKey: ep.RatingKey, Library: ep.Library, SeasonKey: ep.SeasonKey,
		Lifecycle: "submitted", SubmittedAt: fakeNow.Unix(), StartDeadlineAt: fakeNow.Unix() + 30,
	}
	_, _, _ = d.ReserveAnalysisSlot(resDelayed)
	w.sampleSubmittedReservation(t.Context(), &resDelayed, &ep)
	if resDelayed.Lifecycle != "submitted" {
		t.Fatalf("expected submitted when absent at t=0, got %s", resDelayed.Lifecycle)
	}
	fakeNow = fakeNow.Add(2 * time.Second)
	ad.setActivities(media.ActivityInfo{Type: "media.generate.intros", Title: "Generating Intros", Subtitle: "Charmed S01"})
	w.reconcileReservation(t.Context(), cfg)
	gotDelayed, _ := d.GetAnalysisReservation(w.rec.ID)
	if gotDelayed == nil || gotDelayed.Lifecycle != "running" || gotDelayed.StartedAt != fakeNow.Unix() {
		t.Fatalf("expected delayed activity captured at t=2s, got %+v", gotDelayed)
	}
	_ = d.ReleaseAnalysisReservation(w.rec.ID, resDelayed.OperationID)

	// 4. Unrelated activity vs accepted-but-unobserved distinction in logs.
	for _, tc := range []struct {
		name        string
		acts        []media.ActivityInfo
		wantOutcome string
	}{
		{"unrelated", []media.ActivityInfo{{Type: "media.generate.credits", Title: "Credits", Subtitle: "Other Show S01 E01"}}, "outcome=unrelated_activity"},
		{"accepted_unobserved", nil, "outcome=accepted_unobserved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			oldLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
			defer slog.SetDefault(oldLogger)

			ad.setActivities(tc.acts...)
			opID := "op-" + tc.name
			r := db.AnalysisReservation{
				OperationID: opID, ServerID: w.rec.ID, Provider: "plex", Capability: "intro",
				ItemKey: ep.Key, RatingKey: ep.RatingKey, Library: ep.Library, SeasonKey: ep.SeasonKey,
				Lifecycle: "submitted", SubmittedAt: fakeNow.Unix(), StartDeadlineAt: fakeNow.Unix() + 10,
			}
			_, _, _ = d.ReserveAnalysisSlot(r)
			w.sampleSubmittedReservation(t.Context(), &r, &ep)
			fakeNow = fakeNow.Add(15 * time.Second)
			w.reconcileReservation(t.Context(), cfg)
			if !strings.Contains(logBuf.String(), tc.wantOutcome) {
				t.Fatalf("expected %q in log, got:\n%s", tc.wantOutcome, logBuf.String())
			}
		})
	}
}

func TestFLIX122ReconcileFutureUploadAges(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	w, d := newTestWorker(t, newCoordAdapter(), cfg)
	defer w.cancel()
	now := time.Now().Unix()
	futureMtime := time.Now().Add(6 * 24 * time.Hour)
	futureNext := futureMtime.Add(3600 * time.Second).Unix()
	pastMtime := time.Now().Add(-time.Hour)

	// 1. Untouched queued upload with confirmed future mtime -> capped to created_at + 3600.
	_, _ = d.AddUpload(w.rec.ID, db.UploadJob{
		ItemKey: "Series:1", Title: "Future", Library: "Series", Status: "queued",
		Path: "/a.mp4", Identity: fmt.Sprintf("1:1:10:%d", futureMtime.UnixNano()), Bytes: 10, NextAt: futureNext,
	})
	// 2. Ordinary past-mtime upload (next_at <= created_at + 3600) -> untouched.
	_, _ = d.AddUpload(w.rec.ID, db.UploadJob{
		ItemKey: "Series:2", Title: "Normal", Library: "Series", Status: "queued",
		Path: "/b.mp4", Identity: fmt.Sprintf("1:2:10:%d", pastMtime.UnixNano()), Bytes: 10, NextAt: now - 100,
	})
	// 3. Retry job with backoff -> untouched.
	_, _ = d.AddUpload(w.rec.ID, db.UploadJob{
		ItemKey: "Series:3", Title: "Retry", Library: "Series", Status: "retry",
		Path: "/c.mp4", Identity: fmt.Sprintf("1:3:10:%d", futureMtime.UnixNano()), Bytes: 10, NextAt: futureNext,
	})
	n, err := d.ReconcileFutureUploadAges(w.rec.ID, 3600)
	if err != nil || n != 1 {
		t.Fatalf("expected 1 future upload normalized, got n=%d err=%v", n, err)
	}
	jobs, _, _ := d.UploadJobs(w.rec.ID, 1, 10, db.UploadFilters{})
	byTitle := map[string]db.UploadJob{}
	for _, j := range jobs {
		byTitle[j.Title] = j
	}
	if byTitle["Future"].NextAt != byTitle["Future"].CreatedAt+3600 {
		t.Fatalf("future job not capped to created_at+3600: %+v", byTitle["Future"])
	}
	if byTitle["Normal"].NextAt != now-100 {
		t.Fatalf("normal job should be untouched: %+v", byTitle["Normal"])
	}
	if byTitle["Retry"].NextAt != futureNext {
		t.Fatalf("retry backoff job should be untouched: %+v", byTitle["Retry"])
	}
}

func TestSweepAuditRecovery(t *testing.T) {
	for _, mode := range []string{"source-replaced", "restart-source-replaced", "normal", "normal-missing", "restart-missing", "restart-paused", "restart-policy", "restart-replaced", "restart-upload-only", "restart-lost-owner", "conflict", "same-bytes"} {
		t.Run(mode, func(t *testing.T) {
			cfg, dest := realRclone(t)
			m := &cfg.Uploads.Mappings[0]
			m.AnalysisMode = "required"
			m.Accounts = nil
			m.VerifiedRemoteMount = dest
			cfg.LibraryCapabilities = map[string][]string{"Movies": {"credits"}}
			f := filepath.Join(m.Source, "example.mkv")
			to := filepath.Join(dest, "example.mkv")
			if err := os.WriteFile(f, []byte("media"), 0600); err != nil {
				t.Fatal(err)
			}
			it := db.MediaItem{Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Test", Status: "complete", FileParts: []db.MediaFilePart{{Path: f, Key: "p", Size: 5}}}
			ad := newCoordAdapter(it)
			w, d := newTestWorker(t, ad, cfg)
			defer w.cancel()
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{it}); err != nil {
				t.Fatal(err)
			}
			info, _ := os.Stat(f)
			if _, err := d.StableImport(w.rec.ID, f, uploadIdentity(info), time.Now().Unix()-35, 30); err != nil {
				t.Fatal(err)
			}
			if ok, _ := w.observeBackfillItem(it, cfg); !ok {
				t.Fatal("registration")
			}
			w.processItem(&it, cfg)
			job, e := d.AcquireUpload(w.rec.ID)
			if e != nil || !job.AnalysisVerified {
				t.Fatal("initial verification", e)
			}
			if strings.HasPrefix(mode, "restart") {
				saved := *m
				if mode == "restart-upload-only" {
					saved.AnalysisMode = "none"
				}
				ex := db.UploadExecution{Group: "sweeparr-srv1-prior", Started: true, Account: "working", Mapping: &saved}
				if e = d.SaveUploadExecution(w.rec.ID, job.ID, &ex); e != nil {
					t.Fatal(e)
				}
				if e = d.RecoverUploads(w.rec.ID); e != nil {
					t.Fatal(e)
				}
				job, e = d.AcquireUpload(w.rec.ID)
				if e != nil || job.Execution == nil {
					t.Fatal(e)
				}
			}
			switch mode {
			case "source-replaced", "restart-source-replaced":
				if err := os.Rename(f, f+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f, []byte("other"), 0600); err != nil {
					t.Fatal(err)
				}
			case "normal-missing", "restart-missing", "restart-upload-only":
				ad.setMissing("1", []string{"credits"})
			case "restart-paused":
				w.cfg.Paused = true
			case "restart-policy":
				w.cfg.LibraryCapabilities = map[string][]string{"Movies": {"credits", "previews"}}
				ad.setMissing("1", []string{"previews"})
			case "restart-replaced":
				ad.items["1"].FileParts[0].Key = "new"
			case "restart-lost-owner":
				w.cfg.Arr = &config.ArrConfig{Enabled: true, Instances: []config.ArrInstance{{Name: "Radarr", Kind: "radarr", Enabled: true}}}
			case "conflict", "same-bytes":
				data := "other"
				if mode == "same-bytes" {
					data = "media"
				}
				if e = os.WriteFile(to, []byte(data), 0600); e != nil {
					t.Fatal(e)
				}
				if e = os.Chtimes(to, info.ModTime(), info.ModTime()); e != nil {
					t.Fatal(e)
				}
			}
			w.runUpload(t.Context(), cfg.Uploads, job)
			_, src := os.Stat(f)
			body, dst := os.ReadFile(to)
			if mode == "normal" || mode == "same-bytes" {
				if !os.IsNotExist(src) || string(body) != "media" {
					t.Fatal("control failed", src, dst)
				}
				return
			}
			if mode == "conflict" {
				if src != nil || string(body) != "other" {
					t.Fatal("conflict changed content")
				}
				return
			}
			if src != nil || !os.IsNotExist(dst) {
				t.Fatalf("new transfer despite hold: copied=%t removed=%t", dst == nil, os.IsNotExist(src))
			}
			if strings.HasSuffix(mode, "source-replaced") {
				jobs, _, err := d.UploadJobs(w.rec.ID, 1, 10, db.UploadFilters{})
				if err != nil || len(jobs) != 1 {
					t.Fatal(err)
				}
				if jobs[0].AnalysisVerified {
					t.Fatalf("status=%s analysis=%v", jobs[0].Status, jobs[0].AnalysisVerified)
				}
			}
		})
	}
}

func TestFLIX123PreserveScheduledUpload(t *testing.T) {
	w, d := newTestWorker(t, newCoordAdapter(), config.DefaultScannerConfig())
	defer w.cancel()
	now := time.Now()
	held := now.Add(8 * time.Hour).Unix()
	ok, err := d.AddUpload(w.rec.ID, db.UploadJob{ItemKey: "Series:1", Path: "/ep.mp4", Identity: fmt.Sprintf("1:2:10:%d", now.Add(-time.Hour).UnixNano()), Bytes: 10, Status: "queued", NextAt: held})
	if err != nil || !ok {
		t.Fatal(err)
	}
	n, err := d.ReconcileFutureUploadAges(w.rec.ID, 3600)
	if err != nil {
		t.Fatal(err)
	}
	jobs, _, err := d.UploadJobs(w.rec.ID, 1, 10, db.UploadFilters{})
	if err != nil || len(jobs) != 1 {
		t.Fatal(err)
	}
	if jobs[0].NextAt != held {
		t.Fatalf("ordinary past mtime, explicit schedule moved by %ds, normalized %d job(s)", jobs[0].NextAt-held, n)
	}
}

func TestFLIX124Recovery(t *testing.T) {
	for _, mode := range []string{"normal", "restart-missing", "restart-dry", "disabled", "dry", "metadata-loop"} {
		t.Run(mode, func(t *testing.T) {

			cfg, dest := realRclone(t)
			m := &cfg.Uploads.Mappings[0]
			m.AnalysisMode = "required"
			m.Accounts = nil
			m.VerifiedRemoteMount = dest
			cfg.LibraryCapabilities = map[string][]string{"Movies": {"credits"}}
			f := filepath.Join(m.Source, "example.mkv")
			to := filepath.Join(dest, "example.mkv")
			if err := os.WriteFile(f, []byte("media"), 0600); err != nil {
				t.Fatal(err)
			}
			it := db.MediaItem{Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Test", Status: "complete", FileParts: []db.MediaFilePart{{Path: f, Key: "p", Size: 5}}}
			ad := newCoordAdapter(it)
			w, d := newTestWorker(t, ad, cfg)
			defer w.cancel()
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{it}); err != nil {
				t.Fatal(err)
			}
			info, _ := os.Stat(f)
			if _, err := d.StableImport(w.rec.ID, f, uploadIdentity(info), time.Now().Unix()-35, 30); err != nil {
				t.Fatal(err)
			}
			if ok, _ := w.observeBackfillItem(it, cfg); !ok {
				t.Fatal("registration")
			}
			if mode == "metadata-loop" {
				for range 3 {
					if !w.tryCompleteMetadataOnly(&it, cfg) {
						return
					}
				}
				next, _, err := d.PickNextItemForClass(w.rec.ID, cfg, "scan")
				if err != nil {
					t.Fatal(err)
				}
				if next != nil && next.Key == it.Key {
					t.Fatalf("still due immediately after three metadata completions, status=%s", next.Status)
				}
				return
			}
			w.processItem(&it, cfg)
			job, e := d.AcquireUpload(w.rec.ID)
			if e != nil || !job.AnalysisVerified {
				t.Fatal("initial verification", e)
			}
			if strings.HasPrefix(mode, "restart") {
				saved := *m
				ex := db.UploadExecution{Group: "sweeparr-srv1-prior", Started: true, Account: "working", Mapping: &saved}
				if e = d.SaveUploadExecution(w.rec.ID, job.ID, &ex); e != nil {
					t.Fatal(e)
				}
				if e = d.RecoverUploads(w.rec.ID); e != nil {
					t.Fatal(e)
				}
				job, e = d.AcquireUpload(w.rec.ID)
				if e != nil || job.Execution == nil {
					t.Fatal(e)
				}
			}
			switch mode {
			case "restart-dry", "dry":
				snap := w.getCfgSnapshot()
				snap.DryRun = true
				if saved, err := w.UpdateConfig(snap, true); err != nil || !saved.DryRun {
					t.Fatal("dry run unavailable")
				}
			case "disabled":
				copy := *cfg.Uploads
				copy.Enabled = false
				w.cfg.Uploads = &copy
			case "restart-missing":
				ad.setMissing("1", []string{"credits"})
			}
			w.runUpload(t.Context(), cfg.Uploads, job)
			_, src := os.Stat(f)
			body, dst := os.ReadFile(to)
			if mode == "normal" {
				if !os.IsNotExist(src) || string(body) != "media" {
					t.Fatal("control failed", src, dst)
				}
				return
			}
			if src != nil || !os.IsNotExist(dst) {
				t.Fatalf("new transfer despite hold: copied=%t removed=%t", dst == nil, os.IsNotExist(src))
			}

		})
	}
}

func TestFLIX124Scheduling(t *testing.T) {
	for _, mode := range []string{"oversize-head", "playing-follower", "oversize-metadata", "external", "read-only"} {
		t.Run(mode, func(t *testing.T) {

			cfg := config.DefaultScannerConfig()
			cfg.LibraryCapabilities = map[string][]string{"Movies": {"credits"}}
			cfg.CatalogRefreshMinutes = 0
			cfg.Paused = false
			cfg.EnabledLibraries = []string{"Movies"}
			cfg.DriveBudgetGiB = 1
			cfg.PauseOnActiveStreams = true
			cfg.MaxActiveStreams = 1
			if mode == "playing-follower" {
				cfg.MaxActiveStreams = 2
			}
			cfg.HoldPlayingItems = true
			item := db.MediaItem{Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie", Status: "pending", Missing: []string{"credits"}, Bytes: 768 << 20, Parts: []string{"p1"}, FileParts: []db.MediaFilePart{{Path: "/movie.mp4", Key: "p1", Size: 768 << 20}}}
			other := item
			other.Key = "Movies:2"
			other.RatingKey = "2"
			other.Title = "Other"
			other.Bytes = 16 << 20
			other.Parts = []string{"p2"}
			other.FileParts = []db.MediaFilePart{{Path: "/small.mp4", Key: "p2", Size: 16 << 20}}
			ad := &sessionAudit{newCoordAdapter(item, other), false}
			if mode == "external" {
				ad.setActivities(media.ActivityInfo{Type: "media.generate.loudness", Subtitle: "External"})
			}
			w, d := newTestWorker(t, ad, cfg)
			w.refreshReq = false
			w.connected = true
			w.sessionsKnown = true
			if mode == "oversize-metadata" {
				item.Bytes = 2 << 30
				item.FileParts[0].Size = item.Bytes
				ad.items["1"] = &item
			}
			if e := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); e != nil {
				t.Fatal(e)
			}
			if mode == "playing-follower" {
				w.sessions = []media.SessionInfo{{RatingKey: "2"}}
			}
			if mode == "oversize-head" || mode == "playing-follower" {
				if e := d.UpsertItems(w.rec.ID, []db.MediaItem{other}); e != nil {
					t.Fatal(e)
				}
				_, _ = d.EnqueueKeysBy(w.rec.ID, []string{item.Key}, true, "test", "first")
			}
			if mode == "oversize-metadata" || mode == "read-only" {
				ad.setMissing("1", nil)
			}
			if mode == "playing-follower" || mode == "oversize-head" || mode == "read-only" {
				part := "existing"
				if e := d.ReserveParts(w.rec.ID, []string{part}, 768<<20, 24); e != nil {
					t.Fatal(e)
				}
			}
			done := make(chan struct{})
			go func() { w.scanLoop(); close(done) }()
			for range 50 {
				time.Sleep(10 * time.Millisecond)
				if ad.callCount() > 0 {
					break
				}
			}
			w.cancel()
			<-done
			got, _ := d.GetItem(w.rec.ID, item.Key)
			if mode == "oversize-metadata" || mode == "read-only" {
				if got.Status != "complete" || ad.callCount() != 0 {
					t.Fatalf("verified metadata could not complete, state=%s", w.daemonState)
				}
				return
			}
			if mode == "external" {
				if used, _, _ := d.UsedBudgetBytes(w.rec.ID); used != 0 {
					t.Fatalf("external busy held dispatch but charged %d", used)
				}
			}
			expect := mode == "oversize-head"
			if (ad.callCount() > 0) != expect {
				t.Fatalf("state=%s dispatches=%d", w.daemonState, ad.callCount())
			}
			if mode == "oversize-head" && ad.calls[0].ratingKey != "2" {
				t.Fatal("budget exceeded")
			}
		})
	}
}

func TestFLIX124MovieActivity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"368413","title":"The Jungle Book","year":1967,"type":"movie","Media":[{"id":22,"Part":[{"key":"p","file":"/video.mkv","size":100}]}]}]}}`)
	}))
	defer srv.Close()
	a := plex.NewClient(srv.URL, "test", false)
	item, err := a.InspectItemWithOptions(t.Context(), "368413", "Movies", media.InspectOptions{})
	if err != nil || item == nil {
		t.Fatal(err)
	}
	res := &db.AnalysisReservation{Capability: "credits", ItemKey: item.Key, RatingKey: item.RatingKey}
	for _, tc := range []struct {
		sub   string
		match bool
	}{{"The Jungle Book (1967)", true}, {"The Jungle Book (2016)", false}, {"The Jungle Book 2 (2003)", false}} {
		t.Run(tc.sub, func(t *testing.T) {
			if got := activityMatchesReservation(media.ActivityInfo{Type: "media.generate.credits", Subtitle: tc.sub, Title: "Detecting Credits"}, res, item); got != tc.match {
				t.Fatalf("expected match=%t, got %t", tc.match, got)
			}
		})
	}
}

func TestFLIX124Hold(t *testing.T) {
	for _, delta := range []int64{0, 30, 90} {
		t.Run(fmt.Sprint(delta), func(t *testing.T) {
			w, d := newTestWorker(t, newCoordAdapter(), config.DefaultScannerConfig())
			defer w.cancel()
			future := time.Now().Add(7 * time.Hour)
			held := future.Unix() + 3600 + delta
			ok, e := d.AddUpload(w.rec.ID, db.UploadJob{ItemKey: "Series:1", Path: "/ep.mp4", Identity: fmt.Sprintf("1:2:10:%d", future.UnixNano()), Bytes: 10, Status: "queued", NextAt: held})
			if !ok || e != nil {
				t.Fatal(e)
			}
			n, e := d.ReconcileFutureUploadAges(w.rec.ID, 3600)
			if e != nil {
				t.Fatal(e)
			}
			jobs, _, e := d.UploadJobs(w.rec.ID, 1, 10, db.UploadFilters{})
			if e != nil || len(jobs) != 1 {
				t.Fatal(e)
			}
			if delta == 0 {
				if n != 1 || jobs[0].NextAt >= held {
					t.Fatal("age-derived deadline not repaired")
				}
				return
			}
			if jobs[0].NextAt != held {
				t.Fatalf("explicit deadline %ds later than computed age was advanced %ds", delta, held-jobs[0].NextAt)
			}
		})
	}
}

func TestFLIXActivity(t *testing.T) {
	e := makeEpisode("Series", "14", "South Park", 13, 14, "s13", "credits")
	for _, a := range []media.ActivityInfo{
		{Type: "media.generate.loudness", Subtitle: "South Park S13 E14"},
		{Type: "media.generate.credits", Subtitle: "Unrelated S02 E03"},
	} {
		if activityMatchesReservation(a, &db.AnalysisReservation{Capability: "credits", RatingKey: "14"}, &e) {
			t.Errorf("unrelated activity matched credits: %+v", a)
		}
	}
}

func TestFLIXMissingReportThenRecovery(t *testing.T) {
	fake := newFakeMPG(t, "srv-1")
	cfg, video := mpgTestSetup(t, fake.server.URL)
	item := db.MediaItem{Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie", Status: "pending", Missing: []string{"previews"}, FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}}}
	ad := newCoordAdapter(item)
	w, d := newTestWorker(t, ad, cfg)
	w.verifyGrace = 0
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	w.processItem(&item, cfg)
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	if res == nil || res.ExternalJobID == "" {
		t.Fatal("no job")
	}
	fake.mu.Lock()
	fake.jobs["mpg-job-1"]["status"] = "completed"
	delete(fake.jobs, "mpg-job-1/files")
	fake.mu.Unlock()
	w.reconcileReservation(t.Context(), cfg)
	got, _ := d.GetItem(w.rec.ID, item.Key)
	if got.Status == "complete" || strings.Contains(got.LastError, "awaiting_publication") {
		t.Fatal("missing report treated as success")
	}
	fake.mu.Lock()
	fake.jobs["mpg-job-1/files"] = map[string]any{"files": []any{map[string]any{"file": video, "outcome": "generated", "servers": []any{map[string]any{"id": "srv-1", "status": "published"}}}}}
	fake.mu.Unlock()
	p, err := d.AnalysisProgress(w.rec.ID, item.Key, res.FileVersion)
	if err != nil {
		t.Fatal(err)
	}
	a := p.Caps["previews"]
	a.Requested = 1
	p.Caps["previews"] = a
	if err := d.SaveAnalysisProgress(w.rec.ID, item.Key, p); err != nil {
		t.Fatal(err)
	}
	if err := d.MarkItemResult(w.rec.ID, item.Key, got.Status, got.Attempts, 1, got.LastError, got.Missing); err != nil {
		t.Fatal(err)
	}
	w2 := newServerWorker(d, w.rec, ad)
	w2.verifyGrace = 0
	w2.reconcileReservation(t.Context(), cfg)
	got, err = d.GetItem(w.rec.ID, item.Key)
	if err != nil || got == nil {
		t.Fatal("missing item after reconciliation", err)
	}
	w2.processItem(got, cfg)
	if n := fake.submitCount.Load(); n != 1 {
		t.Errorf("submissions after report recovered = %d, want 1", n)
	}
}
