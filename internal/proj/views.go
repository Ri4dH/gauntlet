package proj

import (
	"sort"

	"gauntlet/internal/evolution"
)

// Views return deep copies, so callers may encode them after the lock is
// released while Apply keeps running.

// Season returns the season header.
func (s *State) Season() Season {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.season
}

func (s *State) agentCopy(a *Agent) Agent {
	c := *a
	c.Genome = append([]byte(nil), a.Genome...)
	c.Parents = append([]string{}, a.Parents...)
	var season Metrics
	for _, m := range s.agentGen[a.ID] {
		season.add(*m)
	}
	c.Season = season.finish()
	if m := s.agentGen[a.ID][s.season.Generation]; m != nil {
		c.Generation = m.finish()
	} else {
		c.Generation = Metrics{}.finish()
	}
	return c
}

// Agents returns every agent ever spawned, living ones first, by slot.
func (s *State) Agents() []Agent {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Agent, 0, len(s.agents))
	for _, a := range s.agents {
		out = append(out, s.agentCopy(a))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Alive != out[j].Alive {
			return out[i].Alive
		}
		if out[i].Slot != out[j].Slot {
			return out[i].Slot < out[j].Slot
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Agent returns one agent.
func (s *State) Agent(id string) (Agent, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.agents[id]
	if !ok {
		return Agent{}, false
	}
	return s.agentCopy(a), true
}

func ticketCopy(t *Ticket) Ticket {
	c := *t
	c.AcceptanceCriteria = append([]string{}, t.AcceptanceCriteria...)
	c.Deps = append([]string{}, t.Deps...)
	c.Assignees = append([]string{}, t.Assignees...)
	c.Bids = append([]Bid{}, t.Bids...)
	c.Attempts = append([]string{}, t.Attempts...)
	return c
}

// Tickets returns the current generation's tickets in creation order.
func (s *State) Tickets() []Ticket {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Ticket, 0, len(s.ticketOrder))
	for _, id := range s.ticketOrder {
		out = append(out, ticketCopy(s.tickets[id]))
	}
	return out
}

// Ticket returns one ticket of the current generation.
func (s *State) Ticket(id string) (Ticket, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tickets[id]
	if !ok {
		return Ticket{}, false
	}
	return ticketCopy(t), true
}

func attemptCopy(a *Attempt) Attempt {
	c := *a
	c.Steps = append([]Step{}, a.Steps...)
	c.Gates = append([]Gate{}, a.Gates...)
	c.Violations = append(c.Violations[:0:0], a.Violations...)
	c.Conflicts = append([]string{}, a.Conflicts...)
	c.Subcontracts = append([]string{}, a.Subcontracts...)
	if a.Review != nil {
		r := *a.Review
		r.Claims = append([]Claim{}, a.Review.Claims...)
		c.Review = &r
	}
	return c
}

// Attempt returns one attempt (of any generation).
func (s *State) Attempt(id string) (Attempt, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.attempts[id]
	if !ok {
		return Attempt{}, false
	}
	return attemptCopy(a), true
}

// Attempts returns the given attempts that exist, in order.
func (s *State) Attempts(ids []string) []Attempt {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []Attempt{}
	for _, id := range ids {
		if a, ok := s.attempts[id]; ok {
			out = append(out, attemptCopy(a))
		}
	}
	return out
}

// Subcontracts returns the subcontracts posted by the given attempts.
func (s *State) Subcontracts(attemptIDs []string) []Subcontract {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []Subcontract{}
	for _, id := range attemptIDs {
		if a, ok := s.attempts[id]; ok {
			for _, sid := range a.Subcontracts {
				if sub := s.subs[sid]; sub != nil {
					out = append(out, *sub)
				}
			}
		}
	}
	return out
}

// Generations returns one row per generation started.
func (s *State) Generations() []Generation {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Generation, len(s.generations))
	for i, g := range s.generations {
		out[i] = *g
	}
	return out
}

// LineageView is the lineage DAG.
type LineageView struct {
	Nodes []evolution.LineageNode `json:"nodes"`
	Edges []evolution.LineageEdge `json:"edges"`
	Roots map[string]string       `json:"roots"` // genome -> lineage root
}

// Lineage returns the lineage DAG, nodes sorted by generation born then ID.
func (s *State) Lineage() LineageView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v := LineageView{Nodes: []evolution.LineageNode{}, Edges: s.lineage.Edges(), Roots: map[string]string{}}
	for id, n := range s.lineage.Nodes {
		c := *n
		c.Parents = append([]string{}, n.Parents...)
		c.Agents = append([]string{}, n.Agents...)
		c.Fitness = map[int]int64{}
		for g, f := range n.Fitness {
			c.Fitness[g] = f
		}
		v.Nodes = append(v.Nodes, c)
		v.Roots[id] = s.lineage.Root(id)
	}
	sort.Slice(v.Nodes, func(i, j int) bool {
		if v.Nodes[i].GenerationBorn != v.Nodes[j].GenerationBorn {
			return v.Nodes[i].GenerationBorn < v.Nodes[j].GenerationBorn
		}
		return v.Nodes[i].ID < v.Nodes[j].ID
	})
	return v
}

// LeaderRow is one leaderboard row.
type LeaderRow struct {
	Key     string  `json:"key"` // agent ID, model or lineage root
	Label   string  `json:"label"`
	Agents  int     `json:"agents"`
	Metrics Metrics `json:"metrics"`
}

// Leaderboard groups: agent, model or lineage; scopes: generation (the
// current one) or season. Rows are sorted by profit, descending.
func (s *State) Leaderboard(group, scope string) []LeaderRow {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows := map[string]*LeaderRow{}
	for _, a := range s.agents {
		var m Metrics
		for g, gm := range s.agentGen[a.ID] {
			if scope == "season" || g == s.season.Generation {
				m.add(*gm)
			}
		}
		if scope != "season" && s.agentGen[a.ID][s.season.Generation] == nil && !a.Alive {
			continue // not part of this generation
		}
		key, label := a.ID, a.Name
		switch group {
		case "model":
			key, label = a.Model, a.Model
		case "lineage":
			key, label = a.Lineage, a.Lineage
		}
		r := rows[key]
		if r == nil {
			r = &LeaderRow{Key: key, Label: label}
			rows[key] = r
		}
		r.Agents++
		r.Metrics.add(m)
	}
	out := make([]LeaderRow, 0, len(rows))
	for _, r := range rows {
		r.Metrics = r.Metrics.finish()
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Metrics.Profit != out[j].Metrics.Profit {
			return out[i].Metrics.Profit > out[j].Metrics.Profit
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// AgentMetrics returns an agent's metrics within one generation.
func (s *State) AgentMetrics(agentID string, gen int) Metrics {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m := s.agentGen[agentID][gen]; m != nil {
		return m.finish()
	}
	return Metrics{}.finish()
}

// Finish computes the derived rates of summed metrics.
func (m Metrics) Finish() Metrics { return m.finish() }

// Add sums the counters of o into m (call Finish for the rates).
func (m *Metrics) Add(o Metrics) { m.add(o) }
