package events

import (
	"context"
	"sync"
	"time"
)

// MemStore is an in-memory Store for tests and dry runs.
type MemStore struct {
	mu     sync.RWMutex
	events []Event
	notify *notifier
	closed bool
	now    func() time.Time
}

// NewMemStore returns an empty in-memory store.
func NewMemStore() *MemStore {
	return &MemStore{notify: newNotifier(), now: time.Now}
}

// Append implements Store.
func (m *MemStore) Append(ctx context.Context, evs ...Event) ([]Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(evs) == 0 {
		return nil, nil
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	prepared, err := prepare(evs, m.now())
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	next := int64(len(m.events)) + 1
	for i := range prepared {
		prepared[i].Seq = next + int64(i)
	}
	m.events = append(m.events, prepared...)
	m.mu.Unlock()
	m.notify.Broadcast()
	return prepared, nil
}

// ReadFrom implements Store.
func (m *MemStore) ReadFrom(ctx context.Context, from int64, limit int) ([]Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if from < 1 {
		from = 1
	}
	start := int(from - 1)
	if start >= len(m.events) {
		return nil, nil
	}
	end := len(m.events)
	if limit > 0 && start+limit < end {
		end = start + limit
	}
	out := make([]Event, end-start)
	copy(out, m.events[start:end])
	return out, nil
}

// Subscribe implements Store.
func (m *MemStore) Subscribe(ctx context.Context, from int64) <-chan Event {
	return subscribe(ctx, from, m.notify, m.ReadFrom)
}

// Hash implements Store.
func (m *MemStore) Hash(ctx context.Context, seasonID string) (string, error) {
	return hashEvents(ctx, seasonID, m.ReadFrom)
}

// LastSeq implements Store.
func (m *MemStore) LastSeq(context.Context) (int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return int64(len(m.events)), nil
}

// Close implements Store.
func (m *MemStore) Close() error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.notify.Close()
	return nil
}
