package work

import (
	"sort"
	"sync"

	"gauntlet/internal/evolution"
	"gauntlet/internal/ledger"
	"gauntlet/internal/market"
	"gauntlet/internal/review"
)

// Agent is one member of the population.
type Agent struct {
	ID, Name string
	Slot     int
	Genome   evolution.Genome
	Family   string // model family (reviewer diversity, colors)
	Lineage  string // root seed genome
	Alive    bool
}

// Roster holds the population and which agents are busy (in an attempt,
// review or subcontract). It is safe for concurrent use and implements
// subcontract.Pool.
type Roster struct {
	mu     sync.Mutex
	agents map[string]*Agent
	busy   map[string]bool
	ledger *ledger.Ledger
	stats  *market.Stats
}

// NewRoster returns an empty roster. stats may be nil.
func NewRoster(l *ledger.Ledger, stats *market.Stats) *Roster {
	return &Roster{agents: map[string]*Agent{}, busy: map[string]bool{}, ledger: l, stats: stats}
}

// Add adds (or replaces) an agent.
func (r *Roster) Add(a Agent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.agents[a.ID] = &a
}

// Get returns an agent.
func (r *Roster) Get(id string) (Agent, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.agents[id]
	if !ok {
		return Agent{}, false
	}
	return *a, true
}

// Genome returns an agent's genome (for runtimes and review sessions).
func (r *Roster) Genome(id string) (evolution.Genome, bool) {
	a, ok := r.Get(id)
	return a.Genome, ok
}

// Kill marks an agent dead (bankrupt or eliminated).
func (r *Roster) Kill(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a, ok := r.agents[id]; ok {
		a.Alive = false
	}
}

// Alive returns the living agents sorted by ID.
func (r *Roster) Alive() []Agent {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Agent
	for _, a := range r.agents {
		if a.Alive {
			out = append(out, *a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SetBusy marks an agent busy or idle.
func (r *Roster) SetBusy(id string, busy bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if busy {
		r.busy[id] = true
	} else {
		delete(r.busy, id)
	}
}

// Busy reports whether an agent is busy.
func (r *Roster) Busy(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.busy[id]
}

// Bidder returns an agent as a market bidder with its current balance.
func (r *Roster) Bidder(a Agent) market.Bidder {
	b := market.Bidder{ID: a.ID, Name: a.Name, Genome: a.Genome, Balance: r.ledger.Balance(ledger.AgentAccount(a.ID))}
	if r.stats != nil {
		b.Stats = r.stats.Get(a.ID)
	}
	return b
}

// Idle implements subcontract.Pool: alive, idle agents other than exclude.
func (r *Roster) Idle(exclude string) []market.Bidder {
	var out []market.Bidder
	for _, a := range r.Alive() {
		if a.ID != exclude && !r.Busy(a.ID) {
			out = append(out, r.Bidder(a))
		}
	}
	return out
}

// Claim implements subcontract.Pool.
func (r *Roster) Claim(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a, ok := r.agents[id]; !ok || !a.Alive || r.busy[id] {
		return false
	}
	r.busy[id] = true
	return true
}

// Release implements subcontract.Pool.
func (r *Roster) Release(id string) { r.SetBusy(id, false) }

// Candidates returns the living agents as review candidates.
func (r *Roster) Candidates() []review.Candidate {
	var out []review.Candidate
	for _, a := range r.Alive() {
		out = append(out, r.Candidate(a))
	}
	return out
}

// Candidate returns an agent as a review candidate.
func (r *Roster) Candidate(a Agent) review.Candidate {
	return review.Candidate{ID: a.ID, Family: a.Family, Lineage: a.Lineage, Alive: a.Alive, Busy: r.Busy(a.ID)}
}
