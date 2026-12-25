package db

import (
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestReserveAnalysisSlotHighContention(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "contention.db")
	d, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() {
		if cerr := d.Close(); cerr != nil {
			t.Errorf("close db: %v", cerr)
		}
	}()
	if err := d.UpsertServer(ServerRecord{
		ID:      "srv-1",
		Name:    "srv-1",
		Kind:    "plex",
		URL:     "http://127.0.0.1:32400",
		Enabled: true,
	}); err != nil {
		t.Fatalf("seed server: %v", err)
	}

	const (
		rounds   = 15
		claimers = 8
	)
	for round := 0; round < rounds; round++ {
		var wg sync.WaitGroup
		var winners atomic.Int32
		var errCount atomic.Int32
		var winnerOp atomic.Value
		start := make(chan struct{})

		for c := 0; c < claimers; c++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-start
				opID := fmt.Sprintf("r%d-c%d", round, id)
				ok, existing, rerr := d.ReserveAnalysisSlot(AnalysisReservation{
					ServerID:    "srv-1",
					OperationID: opID,
					Provider:    "plex",
					Capability:  "intro",
					SubjectKind: "season",
					SubjectKey:  fmt.Sprintf("season-%d", round),
					ItemKey:     fmt.Sprintf("item-%d-%d", round, id),
					RatingKey:   fmt.Sprintf("%d", 1000+id),
					Library:     "TV Shows",
					Lifecycle:   "reserved",
				})
				if rerr != nil {
					errCount.Add(1)
					t.Errorf("round %d claimer %d error: %v", round, id, rerr)
					return
				}
				if ok {
					winners.Add(1)
					winnerOp.Store(opID)
				} else if existing == nil || existing.OperationID == "" {
					t.Errorf("round %d claimer %d lost slot without owner info", round, id)
				}
			}(c)
		}

		close(start)
		wg.Wait()

		if errCount.Load() != 0 {
			t.Fatalf("round %d had %d contention errors", round, errCount.Load())
		}
		if winners.Load() != 1 {
			t.Fatalf("round %d expected exactly 1 winner, got %d", round, winners.Load())
		}
		op, _ := winnerOp.Load().(string)
		if err := d.ReleaseAnalysisReservation("srv-1", op); err != nil {
			t.Fatalf("round %d release %s: %v", round, op, err)
		}
	}
}
