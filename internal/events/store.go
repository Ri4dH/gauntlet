package events

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Store is the append-only event log.
type Store interface {
	// Append validates and atomically appends a batch, assigning Seq, ID and
	// TS. Either every event is stored or none is.
	Append(ctx context.Context, evs ...Event) ([]Event, error)
	// ReadFrom returns up to limit events with Seq >= from, in order.
	ReadFrom(ctx context.Context, from int64, limit int) ([]Event, error)
	// Subscribe streams events with Seq >= from: first the backlog, then live
	// events. The channel closes when ctx ends, the store closes, or a read
	// fails; subscribers resume with the next sequence number.
	Subscribe(ctx context.Context, from int64) <-chan Event
	// Hash returns the determinism hash of one season's events.
	Hash(ctx context.Context, seasonID string) (string, error)
	// LastSeq returns the highest assigned sequence number (0 if empty).
	LastSeq(ctx context.Context) (int64, error)
	// Close releases resources.
	Close() error
}

// prepare validates a batch and fills in IDs and timestamps.
func prepare(evs []Event, now time.Time) ([]Event, error) {
	out := make([]Event, len(evs))
	for i, e := range evs {
		if err := e.Validate(); err != nil {
			return nil, fmt.Errorf("append event %d of %d: %w", i+1, len(evs), err)
		}
		if e.ID == "" {
			id, err := newID()
			if err != nil {
				return nil, err
			}
			e.ID = id
		}
		if e.TS.IsZero() {
			e.TS = now
		}
		e.TS = e.TS.UTC()
		out[i] = e
	}
	return out, nil
}

// notifier is a broadcast signal: Wait returns a channel closed on the next
// Broadcast. Taking the channel before reading avoids lost wake-ups.
type notifier struct {
	mu     sync.Mutex
	ch     chan struct{}
	closed bool
}

func newNotifier() *notifier { return &notifier{ch: make(chan struct{})} }

func (n *notifier) Wait() <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ch
}

func (n *notifier) Broadcast() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return
	}
	close(n.ch)
	n.ch = make(chan struct{})
}

// Close wakes every waiter permanently.
func (n *notifier) Close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.closed {
		n.closed = true
		close(n.ch)
	}
}

func (n *notifier) isClosed() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.closed
}

// subscribeBatch is the page size used by subscriptions.
const subscribeBatch = 256

// subscribe runs the shared subscription loop for any store.
func subscribe(ctx context.Context, from int64, n *notifier,
	read func(ctx context.Context, from int64, limit int) ([]Event, error)) <-chan Event {
	out := make(chan Event, subscribeBatch)
	if from < 1 {
		from = 1
	}
	go func() {
		defer close(out)
		cursor := from
		for {
			wake := n.Wait()
			evs, err := read(ctx, cursor, subscribeBatch)
			if err != nil {
				return
			}
			for _, e := range evs {
				select {
				case out <- e:
					cursor = e.Seq + 1
				case <-ctx.Done():
					return
				}
			}
			if len(evs) == subscribeBatch {
				continue
			}
			if n.isClosed() {
				return
			}
			select {
			case <-wake:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

// hashEvents computes the determinism hash by paging through read.
func hashEvents(ctx context.Context, seasonID string,
	read func(ctx context.Context, from int64, limit int) ([]Event, error)) (string, error) {
	h := NewHasher()
	cursor := int64(1)
	for {
		evs, err := read(ctx, cursor, 1000)
		if err != nil {
			return "", err
		}
		for _, e := range evs {
			if e.SeasonID == seasonID {
				if err := h.Add(e); err != nil {
					return "", err
				}
			}
			cursor = e.Seq + 1
		}
		if len(evs) < 1000 {
			return h.Sum(), nil
		}
	}
}
