package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

type coordCall struct {
	ratingKey string
	triggers  []string
	at        time.Time
}

type coordAdapter struct {
	mu             sync.Mutex
	items          map[string]*db.MediaItem
	activities     []media.ActivityInfo
	activitiesErr  error
	calls          []coordCall
	cancelledUUIDs []string
	onTrigger      func(rk string, triggers []string) (int, error)
	activeInFlight int
	maxInFlight    int
}

func newCoordAdapter(items ...db.MediaItem) *coordAdapter {
	m := &coordAdapter{items: map[string]*db.MediaItem{}}
	for i := range items {
		cp := items[i]
		m.items[cp.RatingKey] = &cp
	}
	return m
}

func (a *coordAdapter) Kind() string { return "plex" }
func (a *coordAdapter) Identity(context.Context) (media.ServerIdentity, error) {
	return media.ServerIdentity{FriendlyName: "FLIX", Version: "1.43.6"}, nil
}
func (a *coordAdapter) Sections(context.Context) ([]media.Section, error) { return nil, nil }
func (a *coordAdapter) LibraryDisabledCaps(context.Context, string) ([]string, error) {
	return nil, nil
}
func (a *coordAdapter) LibraryCapModes(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (a *coordAdapter) ListSectionItems(context.Context, media.Section, int, int) ([]db.MediaItem, int, error) {
	return nil, 0, nil
}
func (a *coordAdapter) InspectItem(_ context.Context, rk, _ string) (*db.MediaItem, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	it, ok := a.items[rk]
	if !ok || it == nil {
		return nil, errors.New("not found")
	}
	cp := *it
	cp.Missing = slices.Clone(it.Missing)
	cp.FileParts = slices.Clone(it.FileParts)
	cp.Parts = slices.Clone(it.Parts)
	return &cp, nil
}
func (a *coordAdapter) TriggerAnalyze(_ context.Context, rk string, triggers []string) (int, error) {
	a.mu.Lock()
	a.activeInFlight++
	if a.activeInFlight > a.maxInFlight {
		a.maxInFlight = a.activeInFlight
	}
	a.calls = append(a.calls, coordCall{ratingKey: rk, triggers: slices.Clone(triggers), at: time.Now()})
	fn := a.onTrigger
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.activeInFlight--
		a.mu.Unlock()
	}()
	if fn != nil {
		return fn(rk, triggers)
	}
	return 200, nil
}
func (a *coordAdapter) RefreshSectionPath(context.Context, string, string) error { return nil }
func (a *coordAdapter) Sessions(context.Context) ([]media.SessionInfo, error)    { return nil, nil }
func (a *coordAdapter) Activities(context.Context) ([]media.ActivityInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.activitiesErr != nil {
		return nil, a.activitiesErr
	}
	return slices.Clone(a.activities), nil
}
func (a *coordAdapter) CancelActivity(_ context.Context, uuid string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancelledUUIDs = append(a.cancelledUUIDs, uuid)
	return nil
}
func (a *coordAdapter) CheckServerSettings(context.Context) ([]media.SettingsCheckRow, error) {
	return nil, nil
}
func (a *coordAdapter) FetchThumb(context.Context, string) ([]byte, string, error) {
	return nil, "", nil
}

func (a *coordAdapter) callCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.calls)
}

func (a *coordAdapter) setMissing(rk string, missing []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if it, ok := a.items[rk]; ok {
		it.Missing = slices.Clone(missing)
		if len(missing) == 0 {
			it.Status = "complete"
		} else {
			it.Status = "pending"
		}
	}
}

func (a *coordAdapter) setActivities(acts ...media.ActivityInfo) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.activities = acts
}

func (a *coordAdapter) setActivitiesErr(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.activitiesErr = err
}

func (a *coordAdapter) triggerNames() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, c := range a.calls {
		for _, tr := range c.triggers {
			out = append(out, c.ratingKey+":"+tr)
		}
	}
	return out
}

func makeEpisode(lib, rk, show string, season, ep int, seasonKey string, missing ...string) db.MediaItem {
	return db.MediaItem{
		Key:              lib + ":" + rk,
		RatingKey:        rk,
		Library:          lib,
		Kind:             "episode",
		Title:            fmt.Sprintf("%s E%02d", show, ep),
		GrandparentTitle: show,
		ParentTitle:      fmt.Sprintf("Season %d", season),
		SeasonKey:        seasonKey,
		ParentIndex:      season,
		ItemIndex:        ep,
		Bytes:            1024,
		Parts:            []string{"/library/parts/" + rk + "/file.mkv"},
		FileParts:        []db.MediaFilePart{{Path: fmt.Sprintf("/media/%s/S%02dE%02d.mkv", show, season, ep), Key: "/library/parts/" + rk + "/file.mkv", Size: 1024}},
		Missing:          missing,
		Status:           "pending",
	}
}

// Acceptance 1.1: South Park S13 with active E14 loudness scan blocks simultaneous intro/credits/GPU dispatch.
func TestCoordinationBlocksConcurrentWithExternalLoudnessScan(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "credits", "loudness"}}
	e13 := makeEpisode("Series", "13", "South Park", 13, 13, "s13", "intro", "credits")
	e14 := makeEpisode("Series", "14", "South Park", 13, 14, "s13", "loudness")
	e15 := makeEpisode("Series", "15", "South Park", 13, 15, "s13")
	e15.Status = "complete"
	ad := newCoordAdapter(e13, e14, e15)
	ad.setActivities(media.ActivityInfo{
		UUID:     "ext-loud-14",
		Type:     "media.generate.loudness",
		Title:    "Analyzing Loudness",
		Subtitle: "South Park S13 E14",
	})
	w, d := newTestWorker(t, ad, cfg)
	w.seasonQuietWindow = 0
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{e13, e14, e15}); err != nil {
		t.Fatal(err)
	}
	w.processItem(&e13, cfg)
	if ad.callCount() != 0 {
		t.Fatalf("expected 0 dispatches while E14 loudness scan is active, got %v", ad.triggerNames())
	}
	// Waiting must not count as a failed analysis attempt.
	got13, _ := d.GetItem(w.rec.ID, e13.Key)
	if got13.Attempts != 0 {
		t.Fatalf("waiting on active external scan must not consume attempts, got %d", got13.Attempts)
	}
	// Read-only verification of an already-complete episode must still succeed.
	w.processItem(&e15, cfg)
	got15, _ := d.GetItem(w.rec.ID, e15.Key)
	if got15.Status != "complete" {
		t.Fatalf("expected read-only verification to complete e15, got %+v", got15)
	}
	// External Plex activity must never be cancelled by TriggerStep or CancelAllActivities.
	w.TriggerStep()
	cancelled, _, _ := w.CancelAllActivities(t.Context())
	if cancelled != 0 || len(ad.cancelledUUIDs) != 0 {
		t.Fatalf("Sweeparr must never cancel external Plex activities, cancelled=%d uuids=%v", cancelled, ad.cancelledUUIDs)
	}
}

// Acceptance 1.2: Fail closed when Plex /activities returns an error.
func TestCoordinationFailsClosedOnActivityError(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"credits"}}
	ep := makeEpisode("Series", "1", "South Park", 13, 1, "s13", "credits")
	ad := newCoordAdapter(ep)
	ad.setActivitiesErr(errors.New("plex timeout"))
	w, d := newTestWorker(t, ad, cfg)
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{ep}); err != nil {
		t.Fatal(err)
	}
	w.pollTelemetry()
	w.mu.RLock()
	known := w.activitiesKnown
	actErr := w.activitiesErr
	w.mu.RUnlock()
	if known || actErr == "" {
		t.Fatalf("expected telemetry to record activity error instead of discarding it, known=%v err=%q", known, actErr)
	}
	w.processItem(&ep, cfg)
	if ad.callCount() != 0 {
		t.Fatalf("must fail closed on /activities error, got %v", ad.triggerNames())
	}
	got, _ := d.GetItem(w.rec.ID, ep.Key)
	if got.Attempts != 0 {
		t.Fatalf("activity error deferral must not increment attempts, got %d", got.Attempts)
	}
}

// Acceptance 1.3 & 1.6: Delayed activity beyond telemetry interval & restart after HTTP acceptance.
func TestCoordinationDelayedActivityAndRestartReconcile(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"credits"}}
	e1 := makeEpisode("Series", "1", "South Park", 13, 1, "s13", "credits")
	e2 := makeEpisode("Series", "2", "South Park", 13, 2, "s13", "credits")
	ad := newCoordAdapter(e1, e2)
	w, d := newTestWorker(t, ad, cfg)
	w.startDeadline = 30 * time.Second
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{e1, e2}); err != nil {
		t.Fatal(err)
	}
	// Dispatch e1. Plex returns 200 OK, but /activities does not list it yet.
	w.processItem(&e1, cfg)
	if ad.callCount() != 1 {
		t.Fatalf("expected 1 dispatch for e1, got %d", ad.callCount())
	}
	res, err := d.GetAnalysisReservation(w.rec.ID)
	if err != nil || res == nil || res.Lifecycle != "submitted" {
		t.Fatalf("expected persisted submitted reservation, got res=%+v err=%v", res, err)
	}
	// Simulate process restart with new ServerWorker on same SQLite DB.
	w2 := newServerWorker(d, w.rec, ad)
	w2.startDeadline = 30 * time.Second
	// Trying to process e2 (or even manual retry) must NOT bypass the held slot.
	w2.processItem(&e2, cfg)
	if ad.callCount() != 1 {
		t.Fatalf("restart must honor persisted reservation and block e2, got %v", ad.triggerNames())
	}
	// Reconcile while activity is still delayed within start_deadline_at: slot stays held.
	w2.reconcileReservation(t.Context(), cfg)
	res, _ = d.GetAnalysisReservation(w.rec.ID)
	if res == nil {
		t.Fatal("slot must remain held while waiting for delayed activity within start_deadline_at")
	}
	// Now activity appears, then finishes with credits verified.
	ad.setActivities(media.ActivityInfo{UUID: "op-1", Type: "media.generate.credits", Subtitle: "South Park S13 E01"})
	w2.reconcileReservation(t.Context(), cfg)
	res, _ = d.GetAnalysisReservation(w.rec.ID)
	if res == nil || res.Lifecycle != "running" {
		t.Fatalf("expected reservation to transition to running, got %+v", res)
	}
	ad.setActivities()
	ad.setMissing("1", nil)
	w2.reconcileReservation(t.Context(), cfg)
	res, _ = d.GetAnalysisReservation(w.rec.ID)
	if res != nil {
		t.Fatalf("expected slot released after verification, got %+v", res)
	}
	got1, _ := d.GetItem(w.rec.ID, e1.Key)
	if got1.Status != "complete" {
		t.Fatalf("expected e1 complete after reconcile, got %+v", got1)
	}
	// Now e2 can acquire the slot.
	w2.processItem(&e2, cfg)
	if ad.callCount() != 2 {
		t.Fatalf("expected e2 to dispatch after slot released, got %v", ad.triggerNames())
	}
}

// Acceptance 1.4: Premature activity disappearance before metadata update transitions cleanly without false completion.
func TestCoordinationPrematureDisappearanceReconcilesWithoutFalseVerify(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"credits"}}
	e1 := makeEpisode("Series", "1", "South Park", 13, 1, "s13", "credits")
	ad := newCoordAdapter(e1)
	w, d := newTestWorker(t, ad, cfg)
	w.verifyGrace = 0
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{e1}); err != nil {
		t.Fatal(err)
	}
	w.processItem(&e1, cfg)
	ad.setActivities(media.ActivityInfo{UUID: "op-1", Type: "media.generate.credits", Subtitle: "South Park S13 E01"})
	w.reconcileReservation(t.Context(), cfg)
	// Activity vanishes prematurely while credits is still missing in Plex.
	ad.setActivities()
	w.reconcileReservation(t.Context(), cfg)
	// Verify grace=0 means second reconcile releases slot as retry/unresolved, never complete.
	w.reconcileReservation(t.Context(), cfg)
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	if res != nil {
		t.Fatalf("expected reservation released after verify grace elapsed, got %+v", res)
	}
	got, _ := d.GetItem(w.rec.ID, e1.Key)
	if got.Status == "complete" {
		t.Fatalf("premature disappearance must never mark item complete: %+v", got)
	}
}

// Acceptance 1.7: Separate servers progress concurrently.
func TestCoordinationSeparateServersAreIndependent(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"credits"}}
	e1 := makeEpisode("Series", "1", "Show A", 1, 1, "s1", "credits")
	e2 := makeEpisode("Series", "2", "Show B", 1, 1, "s2", "credits")
	ad1 := newCoordAdapter(e1)
	ad2 := newCoordAdapter(e2)
	w1, d := newTestWorker(t, ad1, cfg)
	rec2 := db.ServerRecord{ID: "srv2", Name: "Server 2", Kind: "plex", URL: "http://plex2:32400", Enabled: true, Config: cfg}
	if err := d.UpsertServer(rec2); err != nil {
		t.Fatal(err)
	}
	w2 := newServerWorker(d, rec2, ad2)
	if err := d.UpsertItems(w1.rec.ID, []db.MediaItem{e1}); err != nil {
		t.Fatal(err)
	}
	if err := d.UpsertItems(w2.rec.ID, []db.MediaItem{e2}); err != nil {
		t.Fatal(err)
	}
	w1.processItem(&e1, cfg)
	w2.processItem(&e2, cfg)
	if ad1.callCount() != 1 || ad2.callCount() != 1 {
		t.Fatalf("separate servers must hold independent slots: s1=%d s2=%d", ad1.callCount(), ad2.callCount())
	}
}

// Acceptance 2.1, 2.2, 2.3: 12 same-season imports -> 1 coordinated intro attempt, then individual credits.
func TestSeasonTwelveImportsOneIntroThenIndividualCredits(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "credits"}}
	cfg.RetryInitialSeconds = 1
	var eps []db.MediaItem
	for i := 1; i <= 12; i++ {
		eps = append(eps, makeEpisode("Series", fmt.Sprint(i), "South Park", 13, i, "s13", "intro", "credits"))
	}
	ad := newCoordAdapter(eps...)
	w, d := newTestWorker(t, ad, cfg)
	w.seasonQuietWindow = 0
	w.startDeadline = 0
	if err := d.UpsertItems(w.rec.ID, eps); err != nil {
		t.Fatal(err)
	}
	// First episode triggers one coordinated intro request.
	w.processItem(&eps[0], cfg)
	if got := ad.triggerNames(); len(got) != 1 || got[0] != "1:intros" {
		t.Fatalf("expected 1 coordinated intro call, got %v", got)
	}
	// Finish intro attempt: Plex finds intro on episodes 1..10, not 11..12.
	for i := 1; i <= 10; i++ {
		ad.setMissing(fmt.Sprint(i), []string{"credits"})
	}
	// Expire start deadline & reconcile so all 12 season members are refreshed individually.
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	res.StartDeadlineAt = time.Now().Unix() - 1
	_ = d.UpdateAnalysisReservation(*res)
	w.reconcileReservation(t.Context(), cfg)
	// Verify all members refreshed independently (11 and 12 must NOT inherit intro from 1..10).
	got1, _ := d.GetItem(w.rec.ID, eps[0].Key)
	got12, _ := d.GetItem(w.rec.ID, eps[11].Key)
	if slices.Contains(got1.Missing, "intro") || !slices.Contains(got12.Missing, "intro") {
		t.Fatalf("season refresh must not share verification: e1=%v e12=%v", got1.Missing, got12.Missing)
	}
	// Next, processing eps[0] must request individual credits (never inferred for siblings).
	w.processItem(&eps[0], cfg)
	if got := ad.triggerNames(); len(got) != 2 || got[1] != "1:credits" {
		t.Fatalf("expected individual credits call for e1, got %v", got)
	}
	// Simulate credits found for e1 only; e2 must still require its own credits call.
	ad.setMissing("1", nil)
	res, _ = d.GetAnalysisReservation(w.rec.ID)
	res.StartDeadlineAt = time.Now().Unix() - 1
	_ = d.UpdateAnalysisReservation(*res)
	w.reconcileReservation(t.Context(), cfg)
	got1, _ = d.GetItem(w.rec.ID, eps[0].Key)
	got2, _ := d.GetItem(w.rec.ID, eps[1].Key)
	if got1.Status != "complete" || !slices.Contains(got2.Missing, "credits") {
		t.Fatalf("credits must be verified per episode: e1=%+v e2=%v", got1.Status, got2.Missing)
	}
	// Process e2 -> credits dispatched for e2; total intro calls across whole season = 1.
	w.processItem(&eps[1], cfg)
	introCalls := 0
	for _, c := range ad.calls {
		if slices.Contains(c.triggers, "intros") {
			introCalls++
		}
	}
	if introCalls != 1 {
		t.Fatalf("expected exactly 1 intro call for 12 same-season imports, got %d (%v)", introCalls, ad.triggerNames())
	}
}

// Acceptance 2.4, 2.5, 2.6, 2.7: Upgrade invalidates batch, missing season keys never group, unchanged no-match persists exhaustion across restart.
func TestSeasonBatchExhaustionUpgradeAndMissingKeys(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
	cfg.MaxAttempts = 1
	// Two episodes in same season s13, one in s14, two with missing season key.
	e1 := makeEpisode("Series", "1", "South Park", 13, 1, "s13", "intro")
	e2 := makeEpisode("Series", "2", "South Park", 13, 2, "s13", "intro")
	eOtherSeason := makeEpisode("Series", "3", "South Park", 14, 1, "s14", "intro")
	eNoKeyA := makeEpisode("Series", "4", "Show X", 1, 1, "", "intro")
	eNoKeyB := makeEpisode("Series", "5", "Show Y", 1, 1, "", "intro")
	ad := newCoordAdapter(e1, e2, eOtherSeason, eNoKeyA, eNoKeyB)
	w, d := newTestWorker(t, ad, cfg)
	w.seasonQuietWindow = 0
	w.startDeadline = 0
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{e1, e2, eOtherSeason, eNoKeyA, eNoKeyB}); err != nil {
		t.Fatal(err)
	}
	// Run intro for s13; Plex finds no match. Batch should exhaust.
	w.processItem(&e1, cfg)
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	res.StartDeadlineAt = time.Now().Unix() - 1
	_ = d.UpdateAnalysisReservation(*res)
	w.reconcileReservation(t.Context(), cfg)
	if ad.callCount() != 1 {
		t.Fatalf("expected 1 call for s13, got %d", ad.callCount())
	}
	// Restart and process e2 in the same unchanged s13: must NOT re-trigger!
	w2 := newServerWorker(d, w.rec, ad)
	w2.seasonQuietWindow = 0
	w2.startDeadline = 0
	w2.processItem(&e2, cfg)
	if ad.callCount() != 1 {
		t.Fatalf("unchanged exhausted season must not re-trigger after restart, got %v", ad.triggerNames())
	}
	// Different season s14 must NOT inherit exhaustion.
	w2.processItem(&eOtherSeason, cfg)
	res, _ = d.GetAnalysisReservation(w.rec.ID)
	if res == nil || res.RatingKey != "3" {
		t.Fatalf("different season must not inherit s13 exhaustion, calls=%v", ad.triggerNames())
	}
	res.StartDeadlineAt = time.Now().Unix() - 1
	_ = d.UpdateAnalysisReservation(*res)
	w2.reconcileReservation(t.Context(), cfg)

	// Missing season keys must never group unrelated shows together.
	w2.processItem(&eNoKeyA, cfg)
	res, _ = d.GetAnalysisReservation(w.rec.ID)
	res.StartDeadlineAt = time.Now().Unix() - 1
	_ = d.UpdateAnalysisReservation(*res)
	w2.reconcileReservation(t.Context(), cfg)
	w2.processItem(&eNoKeyB, cfg)
	if ad.callCount() != 4 {
		t.Fatalf("missing season keys must not coalesce unrelated shows, calls=%v", ad.triggerNames())
	}
	res, _ = d.GetAnalysisReservation(w.rec.ID)
	res.StartDeadlineAt = time.Now().Unix() - 1
	_ = d.UpdateAnalysisReservation(*res)
	w2.reconcileReservation(t.Context(), cfg)

	// Explicit manual retry resets exhaustion for s13.
	if _, err := d.ResetRetries(w.rec.ID, []string{e1.Key}); err != nil {
		t.Fatal(err)
	}
	w2.processItem(&e1, cfg)
	if ad.callCount() != 5 {
		t.Fatalf("explicit retry must clear s13 exhaustion, calls=%v", ad.triggerNames())
	}
	res, _ = d.GetAnalysisReservation(w.rec.ID)
	res.StartDeadlineAt = time.Now().Unix() - 1
	_ = d.UpdateAnalysisReservation(*res)
	w2.reconcileReservation(t.Context(), cfg)

	// File upgrade on e2 changes fingerprint and triggers a fresh coordinated attempt.
	e2Upgraded := e2
	e2Upgraded.FileParts = []db.MediaFilePart{{Path: e2.FileParts[0].Path, Key: "/library/parts/2-v2/file.mkv", Size: 2048}}
	e2Upgraded.Parts = []string{"/library/parts/2-v2/file.mkv"}
	ad.mu.Lock()
	ad.items["2"] = &e2Upgraded
	ad.mu.Unlock()
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{e2Upgraded}); err != nil {
		t.Fatal(err)
	}
	w2.processItem(&e2Upgraded, cfg)
	if ad.callCount() != 6 {
		t.Fatalf("upgrade must invalidate stale season batch, calls=%v", ad.triggerNames())
	}
}

func TestCoordinationQuietWindowCoalescesWithoutWaitingForFullSeason(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro"}}
	e1 := makeEpisode("Series", "1", "South Park", 13, 1, "s13", "intro")
	e2 := makeEpisode("Series", "2", "South Park", 13, 2, "s13", "intro")
	ad := newCoordAdapter(e1, e2)
	w, d := newTestWorker(t, ad, cfg)
	w.seasonQuietWindow = 20 * time.Second
	w.seasonMaxWait = 60 * time.Second
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{e1, e2}); err != nil {
		t.Fatal(err)
	}
	w.processItem(&e1, cfg)
	if ad.callCount() != 0 {
		t.Fatalf("expected initial quiet-window deferral, got %v", ad.triggerNames())
	}
	// Second arrival within quiet window updates fingerprint and still defers without consuming attempts.
	w.processItem(&e2, cfg)
	if ad.callCount() != 0 {
		t.Fatalf("expected coalescing during quiet window, got %v", ad.triggerNames())
	}
	got1, _ := d.GetItem(w.rec.ID, e1.Key)
	got2, _ := d.GetItem(w.rec.ID, e2.Key)
	if got1.Attempts != 0 || got2.Attempts != 0 {
		t.Fatalf("coalescing must not increment attempts: e1=%d e2=%d", got1.Attempts, got2.Attempts)
	}
	// Expire quiet window and verify a single coordinated intro request fires.
	b, _ := d.GetSeasonBatch(w.rec.ID, "Series", "s13")
	b.QuietUntil = time.Now().Unix() - 1
	_ = d.UpsertSeasonBatch(*b)
	w.processItem(&e1, cfg)
	if ad.callCount() != 1 {
		t.Fatalf("expected exactly 1 intro call after quiet window expires, got %v", ad.triggerNames())
	}
}

func TestCoordinationTimeoutAfterSendHoldsSlotForReconcile(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"credits"}}
	e1 := makeEpisode("Series", "1", "South Park", 13, 1, "s13", "credits")
	e2 := makeEpisode("Series", "2", "South Park", 13, 2, "s13", "credits")
	ad := newCoordAdapter(e1, e2)
	ad.onTrigger = func(string, []string) (int, error) {
		return 0, context.DeadlineExceeded
	}
	w, d := newTestWorker(t, ad, cfg)
	w.startDeadline = 30 * time.Second
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{e1, e2}); err != nil {
		t.Fatal(err)
	}
	w.processItem(&e1, cfg)
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	if res == nil || res.Lifecycle != "submitted" {
		t.Fatalf("timeout after HTTP send must hold slot in submitted state, got %+v", res)
	}
	// Manual retry / second item must not double-dispatch while reconciling.
	w.processItem(&e2, cfg)
	if ad.callCount() != 1 {
		t.Fatalf("must not bypass held slot after ambiguous timeout, got %v", ad.triggerNames())
	}
}

// Acceptance 4: Report operations per season, observed concurrency, verified files/hour, and unresolved reasons.
func TestAcceptanceMetricsSummary(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"intro", "credits"}}
	cfg.MaxAttempts = 1
	var eps []db.MediaItem
	for i := 1; i <= 12; i++ {
		eps = append(eps, makeEpisode("Series", fmt.Sprint(i), "South Park", 13, i, "s13", "intro", "credits"))
	}
	ad := newCoordAdapter(eps...)
	w, d := newTestWorker(t, ad, cfg)
	w.seasonQuietWindow = 0
	w.startDeadline = 0
	if err := d.UpsertItems(w.rec.ID, eps); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	// 1 coordinated intro run finds intro on 1..10, no match on 11..12.
	w.processItem(&eps[0], cfg)
	for i := 1; i <= 10; i++ {
		ad.setMissing(fmt.Sprint(i), []string{"credits"})
	}
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	res.StartDeadlineAt = time.Now().Unix() - 1
	_ = d.UpdateAnalysisReservation(*res)
	w.reconcileReservation(t.Context(), cfg)
	// Individual credits runs verify 1..10.
	for i := 0; i < 10; i++ {
		w.processItem(&eps[i], cfg)
		ad.setMissing(fmt.Sprint(i+1), nil)
		r, _ := d.GetAnalysisReservation(w.rec.ID)
		if r != nil {
			r.StartDeadlineAt = time.Now().Unix() - 1
			_ = d.UpdateAnalysisReservation(*r)
			w.reconcileReservation(t.Context(), cfg)
		}
	}
	elapsed := time.Since(started)
	verified := 0
	unresolved := map[string]int{}
	for _, ep := range eps {
		got, _ := d.GetItem(w.rec.ID, ep.Key)
		if got.Status == "complete" {
			verified++
		} else {
			unresolved[got.LastError]++
		}
	}
	ad.mu.Lock()
	ops := len(ad.calls)
	maxConc := ad.maxInFlight
	ad.mu.Unlock()
	if maxConc > 1 {
		t.Fatalf("expected max observed concurrency <= 1, got %d", maxConc)
	}
	if verified != 10 || ops != 11 {
		t.Fatalf("expected 10 verified files and 11 operations (1 intro + 10 credits), got verified=%d ops=%d", verified, ops)
	}
	ratePerHour := float64(verified) / elapsed.Hours()
	t.Logf("ACCEPTANCE_METRICS ops_per_season=%d max_concurrency=%d verified_files=%d elapsed_ms=%d verified_per_hour=%.0f unresolved=%v", ops, maxConc, verified, elapsed.Milliseconds(), ratePerHour, unresolved)
}

func TestNeverStartedNotLabelledNoMatchIncludingPreviewsAndUnchangedSeason(t *testing.T) {
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Movies": {"previews"}, "Series": {"intro"}}
	cfg.MaxAttempts = 1

	mov := db.MediaItem{
		Key: "Movies:10", RatingKey: "10", Library: "Movies", Kind: "movie", Title: "No BIF Movie",
		Status: "pending", Missing: []string{"previews"},
		FileParts: []db.MediaFilePart{{Path: "/media/movie.mkv", Key: "p10", Size: 1024}},
	}
	ep1 := makeEpisode("Series", "21", "Silent Show", 1, 1, "s1", "intro")
	ep2 := makeEpisode("Series", "22", "Silent Show", 1, 2, "s1", "intro")
	ad := newCoordAdapter(mov, ep1, ep2)
	w, d := newTestWorker(t, ad, cfg)
	w.seasonQuietWindow = 0
	w.startDeadline = 0
	w.verifyGrace = 0
	if err := d.UpsertItems(w.rec.ID, []db.MediaItem{mov, ep1, ep2}); err != nil {
		t.Fatal(err)
	}

	// 1. Previews request accepted by Plex with NO observed activity before start deadline -> never_started, NEVER no_match.
	w.processItem(&mov, cfg)
	res, _ := d.GetAnalysisReservation(w.rec.ID)
	res.StartDeadlineAt = time.Now().Unix() - 1
	_ = d.UpdateAnalysisReservation(*res)
	w.reconcileReservation(t.Context(), cfg)
	gotMov, _ := d.GetItem(w.rec.ID, mov.Key)
	if !slices.Contains(gotMov.Missing, "previews") || gotMov.LastError == "" || gotMov.LastError[:14] != "never_started:" {
		t.Fatalf("expected never_started for unobserved previews, got %+v", gotMov)
	}

	// 2. Previews request where activity WAS observed and completed, yet BIF still absent -> failed, NEVER no_match.
	_, _ = d.ResetRetries(w.rec.ID, []string{mov.Key})
	w.processItem(&mov, cfg)
	ad.setActivities(media.ActivityInfo{UUID: "bif-1", Type: "media.generate.bif", Subtitle: mov.Title})
	w.reconcileReservation(t.Context(), cfg)
	ad.setActivities()
	w.reconcileReservation(t.Context(), cfg)
	w.reconcileReservation(t.Context(), cfg)
	gotMov, _ = d.GetItem(w.rec.ID, mov.Key)
	if len(gotMov.LastError) < 7 || gotMov.LastError[:7] != "failed:" {
		t.Fatalf("expected failed (never no_match) for missing previews after observed activity, got %+v", gotMov)
	}

	// 3. Unchanged season with NO observed intro activity -> never_started (bounded by MaxAttempts), NEVER no_match.
	w.processItem(&ep1, cfg)
	res, _ = d.GetAnalysisReservation(w.rec.ID)
	res.StartDeadlineAt = time.Now().Unix() - 1
	_ = d.UpdateAnalysisReservation(*res)
	w.reconcileReservation(t.Context(), cfg)
	gotEp1, _ := d.GetItem(w.rec.ID, ep1.Key)
	if gotEp1.Status != "exhausted" || len(gotEp1.LastError) < 14 || gotEp1.LastError[:14] != "never_started:" {
		t.Fatalf("expected unchanged season with no activity to be never_started (not no_match), got %+v", gotEp1)
	}
	batch, _ := d.GetSeasonBatch(w.rec.ID, "Series", "s1")
	if batch == nil || !batch.Exhausted || len(batch.LastError) < 14 || batch.LastError[:14] != "never_started:" {
		t.Fatalf("expected season batch LastError never_started, got %+v", batch)
	}
}
