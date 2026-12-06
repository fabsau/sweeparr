package engine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

type blockedTelemetry struct {
	*mockMediaAdapter
	enter chan struct{}
	exit  chan struct{}
}

func (a *blockedTelemetry) Identity(ctx context.Context) (media.ServerIdentity, error) {
	close(a.enter)
	<-ctx.Done()
	close(a.exit)
	return media.ServerIdentity{}, ctx.Err()
}

func TestStopCancelsAndWaitsForTelemetry(t *testing.T) {
	mediaServer := &blockedTelemetry{mockMediaAdapter: &mockMediaAdapter{}, enter: make(chan struct{}), exit: make(chan struct{})}
	worker, _ := newTestWorker(t, mediaServer, config.DefaultScannerConfig())
	worker.Start()
	t.Cleanup(worker.Stop)
	select {
	case <-mediaServer.enter:
	case <-time.After(2 * time.Second):
		t.Fatal("telemetry did not start")
	}
	worker.Stop()
	select {
	case <-mediaServer.exit:
	default:
		t.Fatal("worker stopped before telemetry exited")
	}
}

func BenchmarkIdleWorker(b *testing.B) {
	worker, database := newTestWorker(b, &mockMediaAdapter{}, config.DefaultScannerConfig())
	items := make([]db.MediaItem, 10000)
	for index := range items {
		key := fmt.Sprint(index)
		items[index] = db.MediaItem{Key: key, RatingKey: key, Library: "Movies", Kind: "movie", Title: key, Status: "complete"}
	}
	if err := database.UpsertItems(worker.rec.ID, items); err != nil {
		b.Fatal(err)
	}
	for index := range 5000 {
		database.AddScanHistory(db.HistoryRow{ServerID: worker.rec.ID, ItemKey: items[index].Key, Status: "complete"})
	}
	worker.GetStatus()
	b.Run("idle-poll", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			worker.pollTelemetry()
		}
	})
	b.Run("warm-status", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			worker.GetStatus()
		}
	})
}
