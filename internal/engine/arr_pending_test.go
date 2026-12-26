package engine

import (
	"testing"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/media"
)

func TestAcceptedArrImportsSurviveRestartAndActiveBatchReplacement(t *testing.T) {
	adapter := &mockMediaAdapter{sections: []media.Section{{Key: "1", Title: "Movies", Type: "movie", Locations: []string{"/media"}}}}
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Movies"}
	worker, database := newTestWorker(t, adapter, cfg)
	first, err := worker.SubmitArrEvent(t.Context(), "Radarr", "radarr", "Movies", []string{"/media/Film/one.mkv"}, []string{"Film"})
	if err != nil || !first.Accepted {
		t.Fatal(first, err)
	}
	old := worker.arrTriggers[first.Triggers[0].ID]
	worker.retryArrTrigger(old, "Temporary Plex failure")
	restored := newServerWorker(database, worker.rec, adapter)
	pending := restored.arrTriggers[old.ID]
	if pending == nil || pending.attempts != 1 || pending.State != "debouncing" || len(pending.files) != 1 {
		t.Fatalf("accepted import did not survive restart: %+v", pending)
	}
	restored.arrMu.Lock()
	pending.State = "syncing"
	restored.arrMu.Unlock()
	second, err := restored.SubmitArrEvent(t.Context(), "Radarr", "radarr", "Movies", []string{"/media/Film/two.mkv"}, []string{"Film"})
	if err != nil || !second.Accepted || second.Triggers[0].FileCount != 2 {
		t.Fatalf("active import replacement lost a file: %+v %v", second, err)
	}
	restored.removeArrTrigger(pending)
	restarted := newServerWorker(database, worker.rec, adapter)
	next := restarted.arrTriggers[old.ID]
	if next == nil || len(next.files) != 2 {
		t.Fatal("finishing the old batch removed the next durable import")
	}
	restarted.removeArrTrigger(next)
	if len(newServerWorker(database, worker.rec, adapter).ListPendingArrTriggers()) != 0 {
		t.Fatal("completed import was replayed after restart")
	}
}

func TestArrWebhookIsNotAcknowledgedWhenPersistenceFails(t *testing.T) {
	adapter := &mockMediaAdapter{sections: []media.Section{{Key: "1", Title: "Movies", Type: "movie", Locations: []string{"/media"}}}}
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Movies"}
	worker, database := newTestWorker(t, adapter, cfg)
	database.Close()
	result, err := worker.SubmitArrEvent(t.Context(), "Radarr", "radarr", "Movies", []string{"/media/Film/one.mkv"}, nil)
	if err == nil || result.Accepted {
		t.Fatal("an unpersisted import was acknowledged")
	}
}
