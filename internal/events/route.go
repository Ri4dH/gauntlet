package events

import (
	"context"
	"sync"
)

type recorderKey struct{}

// WithRecorder returns a context whose events are recorded by r instead of
// a Router's default. Parallel work (attempts in one round) records into its
// own Buffer this way; the buffers are flushed in a fixed order at the round
// barrier so event logs stay deterministic.
func WithRecorder(ctx context.Context, r Recorder) context.Context {
	return context.WithValue(ctx, recorderKey{}, r)
}

// RecorderFrom returns the recorder set with WithRecorder, if any.
func RecorderFrom(ctx context.Context) (Recorder, bool) {
	r, ok := ctx.Value(recorderKey{}).(Recorder)
	return r, ok && r != nil
}

// Router is a Recorder that records through the context's recorder (see
// WithRecorder) or, if none is set, through Default.
type Router struct {
	Default Recorder
}

// Record implements Recorder.
func (r *Router) Record(ctx context.Context, actor string, p Payload) error {
	if rec, ok := RecorderFrom(ctx); ok {
		return rec.Record(ctx, actor, p)
	}
	return r.Default.Record(ctx, actor, p)
}

// Observed wraps a Store and calls fn with every event it appends, in
// sequence order, after the append succeeds. Projections that must stay
// current (market stats) are fed this way.
type Observed struct {
	Store
	mu sync.Mutex
	fn func(Event)
}

// Observe returns s wrapped so that fn sees every appended event.
func Observe(s Store, fn func(Event)) *Observed { return &Observed{Store: s, fn: fn} }

// Append implements Store.
func (o *Observed) Append(ctx context.Context, evs ...Event) ([]Event, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	out, err := o.Store.Append(ctx, evs...)
	if err != nil {
		return nil, err
	}
	for _, e := range out {
		o.fn(e)
	}
	return out, nil
}

// ReadAll returns every event with Seq >= from, reading in pages.
func ReadAll(ctx context.Context, s Store, from int64) ([]Event, error) {
	var out []Event
	for {
		page, err := s.ReadFrom(ctx, from, 5000)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < 5000 {
			return out, nil
		}
		from = page[len(page)-1].Seq + 1
	}
}
