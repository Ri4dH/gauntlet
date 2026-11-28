// Package events holds the event envelope, the typed payload catalogue, the
// append-only store (SQLite and in-memory), subscriptions and the
// determinism hash. The event log is the only source of truth in Gauntlet.
package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Event is the immutable envelope stored in the log.
type Event struct {
	Seq        int64           `json:"seq"`
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	TS         time.Time       `json:"ts"`
	SeasonID   string          `json:"season_id"`
	Generation int             `json:"generation"`
	Round      int             `json:"round"`
	Actor      string          `json:"actor"`
	Payload    json.RawMessage `json:"payload"`
}

// Payload is implemented by every typed payload in the catalogue.
type Payload interface {
	// EventType returns the canonical event type name.
	EventType() string
}

// Validator is optionally implemented by payloads with semantic rules beyond
// strict JSON decoding.
type Validator interface {
	Validate() error
}

// Actor values.
const (
	ActorSystem = "system"
	ActorUser   = "user"
)

// AgentActor returns the actor string for an agent.
func AgentActor(agentID string) string { return "agent:" + agentID }

var actorRe = regexp.MustCompile(`^(system|user|agent:[A-Za-z0-9_.-]{1,64})$`)

// Meta is the envelope context (season, generation, round) for new events.
type Meta struct {
	SeasonID   string
	Generation int
	Round      int
}

// New builds an unsaved event from a typed payload. Seq, ID and TS are
// assigned by the store on append.
func New(meta Meta, actor string, p Payload) (Event, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return Event{}, fmt.Errorf("marshal %s: %w", p.EventType(), err)
	}
	return Event{
		Type:       p.EventType(),
		SeasonID:   meta.SeasonID,
		Generation: meta.Generation,
		Round:      meta.Round,
		Actor:      actor,
		Payload:    raw,
	}, nil
}

// Validate checks the envelope and decodes the payload strictly against the
// catalogue, running the payload's Validate method if it has one.
func (e Event) Validate() error {
	if !actorRe.MatchString(e.Actor) {
		return fmt.Errorf("event %s: invalid actor %q", e.Type, e.Actor)
	}
	if e.Generation < 0 || e.Round < 0 {
		return fmt.Errorf("event %s: negative generation or round", e.Type)
	}
	_, err := Decode(e.Type, e.Payload)
	return err
}

// Decode strictly decodes a payload of the given type.
func Decode(typ string, raw json.RawMessage) (Payload, error) {
	factory, ok := registry[typ]
	if !ok {
		return nil, fmt.Errorf("unknown event type %q", typ)
	}
	p := factory()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(p); err != nil {
		return nil, fmt.Errorf("event %s: invalid payload: %w", typ, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("event %s: trailing data in payload", typ)
	}
	if v, ok := p.(Validator); ok {
		if err := v.Validate(); err != nil {
			return nil, fmt.Errorf("event %s: %w", typ, err)
		}
	}
	return p, nil
}

// Decode decodes this event's payload into its typed struct.
func (e Event) Decode() (Payload, error) { return Decode(e.Type, e.Payload) }

// newID returns a UUIDv7 string.
func newID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("generate event id: %w", err)
	}
	return id.String(), nil
}

// Recorder appends typed payloads as events. Packages that change state
// depend on this interface, not on a concrete store.
type Recorder interface {
	Record(ctx context.Context, actor string, p Payload) error
}

// Writer is a Recorder that appends directly to a Store using the current
// Meta. It is safe for concurrent use.
type Writer struct {
	store Store
	mu    sync.RWMutex
	meta  Meta
}

// NewWriter returns a Writer for store.
func NewWriter(store Store, meta Meta) *Writer {
	return &Writer{store: store, meta: meta}
}

// SetMeta changes the envelope context for subsequent events.
func (w *Writer) SetMeta(m Meta) {
	w.mu.Lock()
	w.meta = m
	w.mu.Unlock()
}

// Meta returns the current envelope context.
func (w *Writer) Meta() Meta {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.meta
}

// Record appends one event.
func (w *Writer) Record(ctx context.Context, actor string, p Payload) error {
	ev, err := New(w.Meta(), actor, p)
	if err != nil {
		return err
	}
	_, err = w.store.Append(ctx, ev)
	return err
}

// Buffer is a Recorder that collects events in memory, to be flushed later
// in a deterministic order (for example at a round barrier).
type Buffer struct {
	mu     sync.Mutex
	meta   Meta
	events []Event
}

// NewBuffer returns an empty buffer that stamps events with meta.
func NewBuffer(meta Meta) *Buffer { return &Buffer{meta: meta} }

// Record validates and buffers one event.
func (b *Buffer) Record(_ context.Context, actor string, p Payload) error {
	ev, err := New(b.meta, actor, p)
	if err != nil {
		return err
	}
	if err := ev.Validate(); err != nil {
		return err
	}
	ev.TS = time.Now().UTC() // when it happened, not when it was flushed
	b.mu.Lock()
	b.events = append(b.events, ev)
	b.mu.Unlock()
	return nil
}

// Flush appends all buffered events to store as one atomic batch and clears
// the buffer.
func (b *Buffer) Flush(ctx context.Context, store Store) ([]Event, error) {
	b.mu.Lock()
	evs := b.events
	b.events = nil
	b.mu.Unlock()
	if len(evs) == 0 {
		return nil, nil
	}
	return store.Append(ctx, evs...)
}

// Len returns the number of buffered events.
func (b *Buffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.events)
}

// ErrClosed is returned by stores after Close.
var ErrClosed = errors.New("event store closed")
