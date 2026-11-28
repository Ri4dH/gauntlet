package work

import (
	"context"
	"sort"
	"sync"
)

// Turns runs a round's attempts in parallel (bounded by a slot count) while
// keeping the work that touches shared state deterministic. Such work (a
// subcontract: its mini-auction claims idle agents and moves their money) is
// run through Exclusive. It starts only when the round is quiescent, every
// other participant being parked in Exclusive or done, and the parked calls
// run one at a time in (participant order, call number) order.
//
// Between two quiescent points only the participant that just finished an
// exclusive call runs, and its behavior depends only on its own inputs, so
// the order of exclusive calls is the same in every run.
type Turns struct {
	mu      sync.Mutex
	running int // participants neither parked nor done
	parked  []*parkedCall
	active  bool
	slots   chan struct{}
}

type parkedCall struct {
	order, seq int
	ready      chan struct{}
}

// NewTurns returns turns for n participants, at most slots of which run at
// once (slots <= 0 means no limit).
func NewTurns(n, slots int) *Turns {
	t := &Turns{running: n}
	if slots > 0 {
		t.slots = make(chan struct{}, slots)
	}
	return t
}

// Turn is one participant.
type Turn struct {
	t     *Turns
	order int
	seq   int
	slot  bool
	done  bool
}

// Participant returns the participant with the given order (unique, lower
// runs first in exclusive calls).
func (t *Turns) Participant(order int) *Turn { return &Turn{t: t, order: order} }

func (p *Turn) acquire(ctx context.Context) error {
	if p.t.slots == nil || p.slot {
		return nil
	}
	select {
	case p.t.slots <- struct{}{}:
		p.slot = true
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Turn) release() {
	if p.t.slots != nil && p.slot {
		<-p.t.slots
		p.slot = false
	}
}

// Start takes a slot; call it before the participant's work.
func (p *Turn) Start(ctx context.Context) error { return p.acquire(ctx) }

// Done marks the participant finished. It is safe to call more than once.
func (p *Turn) Done() {
	if p.done {
		return
	}
	p.done = true
	p.release()
	p.t.mu.Lock()
	p.t.running--
	p.t.dispatchLocked()
	p.t.mu.Unlock()
}

// Exclusive parks the participant until the round is quiescent and it is
// the first parked call, then runs fn and resumes.
func (p *Turn) Exclusive(ctx context.Context, fn func() error) error {
	p.release()
	p.seq++
	c := &parkedCall{order: p.order, seq: p.seq, ready: make(chan struct{})}
	t := p.t
	t.mu.Lock()
	t.running--
	t.parked = append(t.parked, c)
	sort.Slice(t.parked, func(i, j int) bool {
		if t.parked[i].order != t.parked[j].order {
			return t.parked[i].order < t.parked[j].order
		}
		return t.parked[i].seq < t.parked[j].seq
	})
	t.dispatchLocked()
	t.mu.Unlock()

	select {
	case <-c.ready:
	case <-ctx.Done():
		t.mu.Lock()
		select {
		case <-c.ready: // dispatched meanwhile: run it so the round can go on
			t.mu.Unlock()
		default:
			for i, q := range t.parked {
				if q == c {
					t.parked = append(t.parked[:i], t.parked[i+1:]...)
					break
				}
			}
			t.running++
			t.mu.Unlock()
			return ctx.Err()
		}
	}
	err := fn()
	t.mu.Lock()
	t.running++
	t.active = false
	t.mu.Unlock()
	if aerr := p.acquire(ctx); aerr != nil && err == nil {
		err = aerr
	}
	return err
}

func (t *Turns) dispatchLocked() {
	if t.active || t.running > 0 || len(t.parked) == 0 {
		return
	}
	c := t.parked[0]
	t.parked = t.parked[1:]
	t.active = true
	close(c.ready)
}
