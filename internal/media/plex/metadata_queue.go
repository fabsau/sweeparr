package plex

import (
	"context"
	"sync"
)

// Playback, sessions and health bypass the metadata queue entirely. Keep one
// slot reserved for verification and imports while a catalog page is hydrating.
type metadataQueue struct {
	mu      sync.Mutex
	running int
	waiting [3]int
	changed chan struct{}
}
type requestClass int

const (
	verify requestClass = iota
	discovery
	catalog
)

type queueKey struct{}

func (q *metadataQueue) notify() {
	if q.changed != nil {
		close(q.changed)
	}
	q.changed = make(chan struct{})
}
func (q *metadataQueue) acquire(ctx context.Context) (func(), error) {
	class, _ := ctx.Value(queueKey{}).(requestClass)
	q.mu.Lock()
	q.waiting[class]++
	for {
		if err := ctx.Err(); err != nil {
			q.waiting[class]--
			q.notify()
			q.mu.Unlock()
			return nil, err
		}
		ready := q.running < 2
		for i := requestClass(0); i < class; i++ {
			ready = ready && q.waiting[i] == 0
		}
		if ready {
			q.waiting[class]--
			q.running++
			q.mu.Unlock()
			return func() { q.mu.Lock(); q.running--; q.notify(); q.mu.Unlock() }, nil
		}
		if q.changed == nil {
			q.changed = make(chan struct{})
		}
		changed := q.changed
		q.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
		q.mu.Lock()
	}
}
