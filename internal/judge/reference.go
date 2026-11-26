package judge

import (
	"context"
	"fmt"
	"sync"

	"gauntlet/internal/gitx"
)

// ReferenceSource returns the commit holding the reference implementation
// at a ticket's state: the base project with the reference patches of every
// ticket up to and including that one (in topological order).
type ReferenceSource interface {
	ReferenceCommit(ctx context.Context, ticketID string) (string, error)
}

// ReferenceChain builds reference states lazily by applying patches on top
// of the base commit, caching each state. Tickets outside the chain (fix
// and sub tickets) resolve to the full reference.
type ReferenceChain struct {
	repo  *gitx.Repo
	base  string
	order []string
	patch func(ticketID string) (string, error)

	mu     sync.Mutex
	states []string // states[i] = commit after order[i]
}

// NewReferenceChain returns a chain over order (topological ticket order).
func NewReferenceChain(repo *gitx.Repo, base string, order []string, patch func(ticketID string) (string, error)) *ReferenceChain {
	return &ReferenceChain{repo: repo, base: base, order: order, patch: patch}
}

// ReferenceCommit implements ReferenceSource.
func (c *ReferenceChain) ReferenceCommit(ctx context.Context, ticketID string) (string, error) {
	target := len(c.order) - 1
	for i, id := range c.order {
		if id == ticketID {
			target = i
		}
	}
	if target < 0 {
		return c.base, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.states) <= target {
		i := len(c.states)
		prev := c.base
		if i > 0 {
			prev = c.states[i-1]
		}
		p, err := c.patch(c.order[i])
		if err != nil {
			return "", fmt.Errorf("reference patch %s: %w", c.order[i], err)
		}
		next, err := c.repo.ApplyPatch(ctx, prev, p, "reference "+c.order[i])
		if err != nil {
			return "", fmt.Errorf("reference patch %s: %w", c.order[i], err)
		}
		c.states = append(c.states, next)
	}
	return c.states[target], nil
}
