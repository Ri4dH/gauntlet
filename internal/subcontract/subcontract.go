// Package subcontract lets an agent in an attempt pay another agent for a
// self-contained part of its ticket (docs/economy.md, "Subcontracting"):
// validation, the contractor's snapshot, a mini-auction, escrow, the
// subcontractor's attempt, the acceptance check and settlement.
package subcontract

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/gitx"
	"gauntlet/internal/judge"
	"gauntlet/internal/ledger"
	"gauntlet/internal/market"
	"gauntlet/internal/runtime"
	"gauntlet/internal/sandbox"
)

// Input limits (docs/economy.md).
const (
	MaxTitle        = 80
	MaxInstructions = 4000
	MaxFiles        = 50
)

// Pool is the set of agents a mini-auction may draw on.
type Pool interface {
	// Idle returns the alive, idle agents other than exclude, with current
	// balances and genomes.
	Idle(exclude string) []market.Bidder
	// Claim marks an agent busy. It returns false if the agent is no
	// longer idle.
	Claim(agentID string) bool
	// Release marks a claimed agent idle again.
	Release(agentID string)
}

// Job is one subcontractor attempt to run.
type Job struct {
	AttemptID, AgentID string
	Ticket             runtime.TicketView
	Base               string // the contractor's snapshot commit
	Price, Budget      int64
}

// WorkResult is the outcome of a Job. Head is the committed result.
type WorkResult struct {
	Submitted  bool
	Summary    string
	Head       string
	FailReason string
}

// Worker runs a subcontractor's attempt.
type Worker interface {
	Work(ctx context.Context, job Job) (WorkResult, error)
}

// Acceptor runs an acceptance command on a commit (judge.Judge).
type Acceptor interface {
	RunAcceptance(ctx context.Context, commit, command string) (judge.AcceptanceResult, error)
}

// Config configures a Manager.
type Config struct {
	MaxPerAttempt int           // economy.max_subcontracts_per_attempt
	Timeout       time.Duration // economy.subcontract_timeout
	Runtime       string        // runtime name recorded in AttemptStarted
	BudgetCeiling int64         // per-attempt budget ceiling in credits (0 = none)
}

// Options are a Manager's collaborators.
type Options struct {
	Config   Config
	Market   *market.Market
	Ledger   *ledger.Ledger
	Recorder events.Recorder
	Repo     *gitx.Repo
	Pool     Pool
	Bids     market.ClientFor // metered bid clients (purpose "bid")
	Stats    *market.Stats    // may be nil
	Worker   Worker
	Acceptor Acceptor
	RNG      *rand.Rand // the season's seeded RNG
}

// Contract describes the contractor's attempt.
type Contract struct {
	AttemptID, AgentID, TicketID string
	Difficulty                   int
	Price                        int64
	Genome                       evolution.Genome
	Worktree                     *gitx.Worktree
	// IsSub marks a subcontractor's own attempt (maximum depth is 1).
	IsSub bool
	// Obligations are deposits the agent still owes elsewhere.
	Obligations int64
}

type attemptState struct {
	count     int
	committed int64    // escrow not refunded (counts toward max_share)
	subs      []string // subcontractors, for review exclusion
}

// Manager runs subcontracts. It is safe for concurrent use.
type Manager struct {
	o Options

	mu       sync.Mutex
	seq      int
	attempts map[string]*attemptState
}

// New returns a Manager.
func New(o Options) (*Manager, error) {
	if o.Market == nil || o.Ledger == nil || o.Recorder == nil || o.Repo == nil || o.Pool == nil ||
		o.Bids == nil || o.Worker == nil || o.Acceptor == nil || o.RNG == nil {
		return nil, errors.New("subcontract: missing collaborator")
	}
	if o.Config.Timeout <= 0 {
		o.Config.Timeout = 10 * time.Minute
	}
	if o.Config.Runtime == "" {
		o.Config.Runtime = "builtin"
	}
	return &Manager{o: o, attempts: map[string]*attemptState{}}, nil
}

// Subcontractors returns the agents that took subcontracts on an attempt
// (they may not review it).
func (m *Manager) Subcontractors(attemptID string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st := m.attempts[attemptID]; st != nil {
		return append([]string(nil), st.subs...)
	}
	return nil
}

// Host returns the tool host for a contractor's attempt. It is nil for a
// subcontractor's own attempt, which hides the subcontract tool.
func (m *Manager) Host(c Contract) runtime.ToolHost {
	if c.IsSub || c.Worktree == nil {
		return nil
	}
	return host{m: m, c: c}
}

type host struct {
	m *Manager
	c Contract
}

func (h host) Subcontract(ctx context.Context, req runtime.SubcontractRequest) (runtime.SubcontractResult, error) {
	return h.m.Subcontract(ctx, h.c, req)
}

// ValidationError is a rejected subcontract request; the agent sees it as a
// tool error.
type ValidationError struct{ msg string }

func (e *ValidationError) Error() string { return e.msg }

func invalid(format string, args ...any) error {
	return &ValidationError{msg: fmt.Sprintf(format, args...)}
}

// state returns the attempt's state, creating it.
func (m *Manager) state(attemptID string) *attemptState {
	st := m.attempts[attemptID]
	if st == nil {
		st = &attemptState{}
		m.attempts[attemptID] = st
	}
	return st
}

// validate checks a request against docs/economy.md, step 1. It must be
// called with m.mu held.
func (m *Manager) validate(c Contract, req runtime.SubcontractRequest, st *attemptState) error {
	switch {
	case c.IsSub:
		return invalid("a subcontractor cannot subcontract")
	case !c.Genome.SubcontractPolicy.Enabled:
		return invalid("subcontracting is disabled for this agent")
	case st.count >= m.o.Config.MaxPerAttempt:
		return invalid("this attempt already made %d subcontracts (the maximum)", st.count)
	case strings.TrimSpace(req.Title) == "" || utf8.RuneCountInString(req.Title) > MaxTitle:
		return invalid("title must be 1 to %d characters", MaxTitle)
	case strings.TrimSpace(req.Instructions) == "" || utf8.RuneCountInString(req.Instructions) > MaxInstructions:
		return invalid("instructions must be 1 to %d characters", MaxInstructions)
	case len(req.Files) > MaxFiles:
		return invalid("at most %d files", MaxFiles)
	}
	for _, f := range req.Files {
		p, err := sandbox.SafeJoin(c.Worktree.Path, f)
		if err != nil {
			return invalid("file %q: unsafe path", f)
		}
		if strings.Split(strings.TrimPrefix(f, "./"), "/")[0] == ".git" {
			return invalid("file %q: not allowed", f)
		}
		if _, err := os.Lstat(p); err != nil {
			return invalid("file %q does not exist", f)
		}
	}
	if err := judge.ValidateAcceptanceCommand(req.AcceptanceCommand); err != nil {
		return invalid("%v", err)
	}
	if req.MaxPrice <= 0 {
		return invalid("max_price must be at least 1")
	}
	if avail := m.o.Ledger.Balance(ledger.AgentAccount(c.AgentID)) - c.Obligations; req.MaxPrice > avail {
		return invalid("max_price %d is more than you can cover (%d credits)", req.MaxPrice, max(0, avail))
	}
	if left := runtime.SubcontractAllowance(c.Genome, c.Price) - st.committed; req.MaxPrice > left {
		return invalid("max_price %d is over your remaining subcontract allowance of %d credits", req.MaxPrice, max(0, left))
	}
	return nil
}
