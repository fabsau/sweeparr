package plex

import (
	"context"
	"testing"
	"time"
)

func TestVerificationPrecedesBulkAndCancellationFreesQueue(t *testing.T) {
	var q metadataQueue
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	a, _ := q.acquire(ctx)
	b, _ := q.acquire(ctx)
	defer b()
	got := make(chan requestClass, 3)
	for _, class := range []requestClass{catalog, discovery, verify} {
		go func() {
			release, err := q.acquire(context.WithValue(ctx, queueKey{}, class))
			if err == nil {
				got <- class
				release()
			}
		}()
	}
	for {
		q.mu.Lock()
		ready := q.waiting == [3]int{1, 1, 1}
		q.mu.Unlock()
		if ready {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if _, err := q.acquire(canceled); err == nil {
		t.Fatal("canceled request admitted")
	}
	a()
	for _, want := range []requestClass{verify, discovery, catalog} {
		select {
		case actual := <-got:
			if actual != want {
				t.Fatal(actual, want)
			}
		case <-ctx.Done():
			t.Fatal("queue blocked")
		}
	}
}
