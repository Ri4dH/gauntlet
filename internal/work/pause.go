package work

import (
	"context"
	"sync"
)

// Pause is the Arena pause switch. The round loop waits on it before each
// round, so a pause takes effect at the next round boundary and never
// splits a round.
type Pause struct {
	mu     sync.Mutex
	paused bool
	resume chan struct{}
}

// NewPause returns an unpaused switch.
func NewPause() *Pause { return &Pause{resume: make(chan struct{})} }

// Set pauses (true) or resumes (false).
func (p *Pause) Set(paused bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused == paused {
		return
	}
	p.paused = paused
	if !paused {
		close(p.resume)
		p.resume = make(chan struct{})
	}
}

// Paused reports whether the switch is set.
func (p *Pause) Paused() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.paused
}

// Wait blocks while paused.
func (p *Pause) Wait(ctx context.Context) error {
	for {
		p.mu.Lock()
		paused, ch := p.paused, p.resume
		p.mu.Unlock()
		if !paused {
			return ctx.Err()
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
