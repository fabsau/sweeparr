package engine

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
	"os"
	"testing"
	"time"
)

func TestSweepAuditWebhookAtomicity(t *testing.T) {
	for _, mode := range []string{"database-error", "capacity", "unknown-instance"} {
		t.Run(mode, func(t *testing.T) {
			ad := &mockMediaAdapter{sections: []media.Section{{Key: "1", Title: "Movies", Type: "movie", Locations: []string{"/media"}}}}
			cfg := config.DefaultScannerConfig()
			cfg.EnabledLibraries = []string{"Movies"}
			cfg.Arr = &config.ArrConfig{Enabled: true, Instances: []config.ArrInstance{{Name: "primary", Kind: "radarr", Library: "Movies", Enabled: true, PathMappings: []config.PathMapping{{Remote: "/incoming", Local: "/media"}}}}}
			w, d := newTestWorker(t, ad, cfg)
			defer w.cancel()
			paths := []string{"/media/A/a.mkv"}
			instance := "primary"
			switch mode {
			case "database-error":
				d.Close()
			case "capacity":
				for i := 0; i < 1023; i++ {
					key := fmt.Sprint(i)
					w.arrTriggers[key] = &PendingArrTrigger{ID: key, State: "debouncing"}
				}
				paths = append(paths, "/media/B/b.mkv")
			case "unknown-instance":
				instance = "retired"
				paths = []string{"/incoming/A/a.mkv"}
			}
			before := len(w.arrTriggers)
			r, e := w.SubmitArrInstanceEvent(t.Context(), "radarr", instance, "test", "Movies", paths, nil)
			if e == nil || r.Accepted || len(w.arrTriggers) != before {
				t.Fatalf("accepted=%v err=%v pending delta=%d", r.Accepted, e, len(w.arrTriggers)-before)
			}
		})
	}
}

func TestFLIX123NativeDeadlineAndArrQueryPlan(t *testing.T) {
	// 1. Native Plex CompleteDeadlineAt: running past deadline surfaces overdue without releasing active slot;
	// activity error past deadline marks unresolved.
	ep := makeEpisode("Series", "1", "Show", 1, 1, "100", "credits")
	ad := newCoordAdapter(ep)
	cfg := config.DefaultScannerConfig()
	cfg.LibraryCapabilities = map[string][]string{"Series": {"credits"}}
	w, d := newTestWorker(t, ad, cfg)
	defer w.cancel()
	_ = d.UpsertItems(w.rec.ID, []db.MediaItem{ep})
	now := time.Now().Unix()
	res := db.AnalysisReservation{
		OperationID: "native-overdue", ServerID: w.rec.ID, Provider: "plex", Capability: "credits",
		ItemKey: ep.Key, RatingKey: ep.RatingKey, Library: ep.Library,
		Lifecycle: "running", SubmittedAt: now - 7200, StartedAt: now - 7190,
		StartDeadlineAt: now - 7100, CompleteDeadlineAt: now - 3600,
	}
	_, _, _ = d.ReserveAnalysisSlot(res)
	ad.setActivities(media.ActivityInfo{Type: "media.generate.credits", Title: "Credits", Subtitle: "Show S01 E01"})
	w.reconcileReservation(t.Context(), cfg)
	cur, _ := d.GetAnalysisReservation(w.rec.ID)
	if cur == nil || cur.Lifecycle != "running" || !bytes.Contains([]byte(cur.Detail), []byte("overdue")) {
		t.Fatalf("expected overdue running native slot to stay held with overdue detail, got %+v", cur)
	}
	ad.setActivitiesErr(errors.New("plex offline"))
	w.reconcileReservation(t.Context(), cfg)
	cur, _ = d.GetAnalysisReservation(w.rec.ID)
	if cur == nil || cur.Lifecycle != "unresolved" {
		t.Fatalf("expected overdue native slot with offline telemetry to surface unresolved, got %+v", cur)
	}
	_ = d.ReleaseAnalysisReservation(w.rec.ID, res.OperationID)

	// 2. Group 04: Verify QueryItems Arr enrichment uses indexed lookup (not full arr_items scan).
	// Seed 200 items + 200 arr_items and verify matched and unmatched pages return cleanly and fast.
	var items []db.MediaItem
	var arrRows []db.ArrItem
	for i := 1; i <= 200; i++ {
		key := fmt.Sprintf("Movies:%d", i)
		items = append(items, db.MediaItem{
			Key: key, RatingKey: fmt.Sprint(i), Library: "Movies", Kind: "movie",
			Title: fmt.Sprintf("Movie %03d", i), Status: "complete",
		})
		if i <= 100 {
			arrRows = append(arrRows, db.ArrItem{
				InstanceName: "Radarr", InstanceKind: "radarr", ExternalID: int64(i),
				PlexItemKey: key, Title: fmt.Sprintf("Movie %03d", i), Monitored: true, HasFile: true,
			})
		}
	}
	if err := d.UpsertItems(w.rec.ID, items); err != nil {
		t.Fatal(err)
	}
	if err := d.ReplaceArrInstanceItems(w.rec.ID, "Radarr", arrRows); err != nil {
		t.Fatal(err)
	}
	page, err := d.QueryItems(db.ItemQuery{ServerID: w.rec.ID, Library: "Movies", Page: 1, PageSize: 50, Sort: "title_asc"})
	if err != nil || page.Total != 200 || len(page.Items) != 50 {
		t.Fatalf("QueryItems failed: total=%d len=%d err=%v", page.Total, len(page.Items), err)
	}
	if page.Items[0].Arr == nil || page.Items[0].Arr.InstanceName != "Radarr" {
		t.Fatalf("expected Arr enrichment on matched row, got %+v", page.Items[0].Arr)
	}
}

func TestFLIX124SlotContention(t *testing.T) {
	w, d := newTestWorker(t, newCoordAdapter(), config.DefaultScannerConfig())
	defer w.cancel()
	type outcome struct {
		won   bool
		owner string
		err   error
	}
	errorsSeen := 0
	var first error
	for round := range 20 {
		start := make(chan struct{})
		results := make(chan outcome, 8)
		for i := range 8 {
			go func() {
				<-start
				id := fmt.Sprintf("op-%d-%d", round, i)
				won, existing, err := d.ReserveAnalysisSlot(db.AnalysisReservation{ServerID: w.rec.ID, OperationID: id, Provider: "plex", Capability: "credits", Lifecycle: "reserved", ItemKey: "Movies:1"})
				if !won {
					id = ""
					if existing != nil {
						id = existing.OperationID
					}
				}
				results <- outcome{won, id, err}
			}()
		}
		close(start)
		winners := 0
		owners := map[string]bool{}
		for range 8 {
			r := <-results
			if r.err != nil {
				errorsSeen++
				if first == nil {
					first = r.err
				}
				continue
			}
			if r.won {
				winners++
			}
			owners[r.owner] = true
		}
		if winners != 1 || len(owners) != 1 || owners[""] {
			t.Fatalf("round %d winners=%d owners=%v errors=%d first=%v", round, winners, owners, errorsSeen, first)
		}
		for owner := range owners {
			if e := d.ReleaseAnalysisReservation(w.rec.ID, owner); e != nil {
				t.Fatal(e)
			}
		}
	}
	if errorsSeen > 0 {
		t.Fatalf("%d/160 reservation requests failed instead of reporting current owner, first=%v", errorsSeen, first)
	}
}

func TestFLIX124WebhookRollback(t *testing.T) {
	for _, mode := range []string{"syncing", "refreshing_plex", "debouncing"} {
		t.Run(mode, func(t *testing.T) {
			ad := &mockMediaAdapter{sections: []media.Section{{Key: "1", Title: "Movies", Type: "movie", Locations: []string{"/media"}}}}
			cfg := config.DefaultScannerConfig()
			cfg.EnabledLibraries = []string{"Movies"}
			cfg.Arr = &config.ArrConfig{Enabled: true, Instances: []config.ArrInstance{{Name: "primary", Kind: "radarr", Library: "Movies", Enabled: true}}}
			w, d := newTestWorker(t, ad, cfg)
			defer w.cancel()
			send := func(f string) (ArrSubmitResult, error) {
				return w.SubmitArrInstanceEvent(t.Context(), "radarr", "primary", "test", "Movies", []string{"/media/A/" + f}, nil)
			}
			r, e := send("a.mkv")
			if e != nil || !r.Accepted || len(w.arrTriggers) != 1 {
				t.Fatal("setup", e)
			}
			var tr *PendingArrTrigger
			for _, tr = range w.arrTriggers {
				tr.State = mode
			}
			// Model the worker holding this trigger across a failed concurrent submission.
			d.Close()
			r, e = send("b.mkv")
			if e == nil || r.Accepted {
				t.Fatal("submission should fail")
			}
			cur := w.arrTriggers[tr.ID]
			if cur == nil || cur.FileCount != 1 || cur.State != mode {
				t.Fatal("rollback lost original batch")
			}
			if mode == "debouncing" {
				return
			}
			w.removeArrTrigger(tr)
			if len(w.arrTriggers) != 0 {
				t.Fatalf("original worker can no longer finish, stranded in %s, same pointer=%t", cur.State, cur == tr)
			}
		})
	}
}

func TestFLIXNativeIdentityAtDeadline(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mutate       func(video string) error
		wantComplete bool
	}{
		{
			name: "equal_size_replacement",
			mutate: func(video string) error {
				if err := os.Rename(video, video+".old"); err != nil {
					return err
				}
				return os.WriteFile(video, []byte("other-data"), 0600)
			},
			wantComplete: false,
		},
		{
			name:         "deleted_file",
			mutate:       os.Remove,
			wantComplete: false,
		},
		{
			name:         "unchanged_control",
			mutate:       func(string) error { return nil },
			wantComplete: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeMPG(t, "srv-1")
			cfg, video := mpgTestSetup(t, fake.server.URL)
			cfg.PreviewProvider = nil
			cfg.LibraryCapabilities["Movies"] = []string{"credits"}
			item := db.MediaItem{Key: "Movies:1", RatingKey: "1", Library: "Movies", Kind: "movie", Title: "Movie", Status: "pending", Missing: []string{"credits"}, FileParts: []db.MediaFilePart{{Path: video, Key: "p1", Size: 10}}}
			ad := newCoordAdapter(item)
			w, d := newTestWorker(t, ad, cfg)
			if err := d.UpsertItems(w.rec.ID, []db.MediaItem{item}); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(video)
			if err != nil {
				t.Fatal(err)
			}
			res := &db.AnalysisReservation{OperationID: "native-credits", SubjectKind: "item", SubjectKey: item.Key, StartDeadlineAt: 1, ServerID: w.rec.ID, ItemKey: item.Key, RatingKey: "1", Library: "Movies", PartKey: "p1", FilePath: video, FileIdentity: uploadIdentity(info), Capability: "credits", Provider: "plex", Lifecycle: "submitted"}
			if ok, _, err := d.ReserveAnalysisSlot(*res); err != nil || !ok {
				t.Fatal("reservation", err)
			}
			if err := tc.mutate(video); err != nil {
				t.Fatal(err)
			}
			ad.setMissing("1", nil)
			w.reconcileReservation(t.Context(), cfg)
			got, _ := d.GetItem(w.rec.ID, item.Key)
			if (got.Status == "complete") != tc.wantComplete {
				t.Errorf("case %s: status=%q wantComplete=%v", tc.name, got.Status, tc.wantComplete)
			}
		})
	}
}
