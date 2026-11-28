// Package report writes the season report (docs/season0.md, "Report
// output") and exports genomes (docs/evolution.md, "Export"). Everything
// is derived from the runs' event logs; the season config saved with each
// run supplies the economy settings.
package report

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/proj"
	"gauntlet/internal/season"
)

// Run is one season run, folded for the report.
type Run struct {
	ID, Season, Arm string
	Seed            int64
	Config          *config.Season // nil if the run predates season.json
	State           *proj.State
	// Members are the agents alive when each generation started.
	Members map[int][]string
	// Tickets is the number of regular tickets per generation.
	Tickets   int
	Bugs      []Bug
	Claims    []Claim
	Subs      []Sub
	TotalCost int64 // credits, every metered call
	// Heldout is per genome: runs and passes.
	Heldout map[string][2]int
	LastSeq int64
}

// Bug is an escaped bug and where it shows in the log.
type Bug struct {
	ID, TicketID, AttemptID, AgentID, Model, Method string
	Tests                                           []string
	Generation                                      int
	Clawback                                        int64
	FromSeq, Seq                                    int64 // clip range: the culprit attempt's start to the attribution
}

// Claim is a verified bug claim.
type Claim struct {
	ID, AttemptID, ReviewerID, Reason string
	Generation                        int
	FromSeq, Seq                      int64
}

// Sub is a settled subcontract.
type Sub struct {
	ID, ContractorAttempt, AgentID string
	Accepted                       bool
	Payment, Cost                  int64
	Generation                     int
	FromSeq, Seq                   int64
}

// Profit is the subcontractor's payment minus its token cost.
func (s Sub) Profit() int64 { return s.Payment - s.Cost }

// LoadRun reads <dataDir>/runs/<runID>.
func LoadRun(ctx context.Context, dataDir, runID string) (*Run, error) {
	name, seed, arm, ok := season.ParseRunID(runID)
	if !ok {
		return nil, fmt.Errorf("%q is not a run ID", runID)
	}
	dir := filepath.Join(dataDir, "runs", runID)
	store, err := events.OpenSQLite(filepath.Join(dir, "events.db"))
	if err != nil {
		return nil, fmt.Errorf("open run %s: %w", runID, err)
	}
	defer store.Close()
	r, err := FromStore(ctx, store)
	if err != nil {
		return nil, fmt.Errorf("run %s: %w", runID, err)
	}
	r.ID, r.Season, r.Seed, r.Arm = runID, name, seed, arm
	if b, err := os.ReadFile(filepath.Join(dir, "season.json")); err == nil {
		var s config.Season
		if json.Unmarshal(b, &s) == nil {
			r.Config = &s
		}
	}
	return r, nil
}

// FromStore folds an event log (ID, season, seed and arm come from the
// run ID when it parses).
func FromStore(ctx context.Context, store events.Store) (*Run, error) {
	evs, err := events.ReadAll(ctx, store, 1)
	if err != nil {
		return nil, err
	}
	r := &Run{State: proj.Build(evs), Members: map[int][]string{}, Heldout: map[string][2]int{}, Arm: "evolution"}
	season := r.State.Season()
	r.ID = season.ID
	if name, seed, arm, ok := seasonID(season.ID); ok {
		r.Season, r.Seed, r.Arm = name, seed, arm
	}
	alive := map[string]bool{}
	attemptStart := map[string]int64{}
	attemptAgent := map[string]string{}
	attemptTicket := map[string]string{}
	attemptCost := map[string]int64{}
	bugs := map[string]*Bug{}
	claims := map[string]*Claim{}
	reviewStart := map[string]int64{}
	subs := map[string]*Sub{}
	for _, e := range evs {
		r.LastSeq = e.Seq
		p, err := e.Decode()
		if err != nil {
			return nil, err
		}
		switch v := p.(type) {
		case *events.AgentSpawned:
			alive[v.AgentID] = true
		case *events.AgentEliminated:
			delete(alive, v.AgentID)
		case *events.GenerationStarted:
			ids := make([]string, 0, len(alive))
			for id := range alive {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			r.Members[v.Generation] = ids
			if v.Generation == 1 || r.Tickets == 0 {
				r.Tickets = len(v.TicketIDs)
			}
		case *events.AttemptStarted:
			attemptStart[v.AttemptID], attemptAgent[v.AttemptID], attemptTicket[v.AttemptID] = e.Seq, v.AgentID, v.TicketID
		case *events.TokensMetered:
			r.TotalCost += v.Cost
			attemptCost[v.AttemptID] += v.Cost
		case *events.EscapedBugDetected:
			bugs[v.BugID] = &Bug{ID: v.BugID, Tests: append([]string{}, v.Tests...), Generation: e.Generation}
		case *events.BugAttributed:
			b := bugs[v.BugID]
			if b == nil {
				b = &Bug{ID: v.BugID, Tests: []string{}, Generation: e.Generation}
				bugs[v.BugID] = b
			}
			b.AttemptID, b.AgentID, b.Method, b.Seq = v.AttemptID, v.AgentID, v.Method, e.Seq
			b.TicketID, b.FromSeq = attemptTicket[v.AttemptID], attemptStart[v.AttemptID]
			if a, ok := r.State.Agent(v.AgentID); ok {
				b.Model = a.Model
			}
		case *events.Transfer:
			if v.Reason == "clawback" {
				if b := bugs[v.Ref]; b != nil {
					b.Clawback += v.Amount
				}
			}
			if v.Reason == "subcontract_payment" {
				if s := subs[v.Ref]; s != nil {
					s.Payment += v.Amount
				}
			}
		case *events.ReviewAssigned:
			reviewStart[v.AttemptID] = e.Seq
		case *events.BugClaimSubmitted:
			claims[v.ClaimID] = &Claim{ID: v.ClaimID, AttemptID: v.AttemptID, ReviewerID: v.ReviewerID, Generation: e.Generation,
				FromSeq: reviewStart[v.AttemptID]}
		case *events.BugClaimVerified:
			if c := claims[v.ClaimID]; c != nil {
				c.Reason, c.Seq = v.Reason, e.Seq
				r.Claims = append(r.Claims, *c)
			}
		case *events.SubcontractPosted:
			subs[v.SubID] = &Sub{ID: v.SubID, ContractorAttempt: v.ContractorAttemptID, Generation: e.Generation, FromSeq: e.Seq}
		case *events.SubcontractAwarded:
			if s := subs[v.SubID]; s != nil {
				s.AgentID = v.AgentID
			}
		case *events.SubcontractSettled:
			if s := subs[v.SubID]; s != nil {
				s.Accepted, s.Seq = v.Accepted, e.Seq
			}
		case *events.HeldoutResult:
			h := r.Heldout[v.GenomeID]
			h[0]++
			if v.Passed {
				h[1]++
			}
			r.Heldout[v.GenomeID] = h
		}
	}
	for _, b := range bugs {
		r.Bugs = append(r.Bugs, *b)
	}
	sort.Slice(r.Bugs, func(i, j int) bool { return r.Bugs[i].ID < r.Bugs[j].ID })
	for _, s := range subs {
		if s.Seq == 0 {
			continue // never settled
		}
		s.Cost = attemptCost[s.ID]
		r.Subs = append(r.Subs, *s)
	}
	sort.Slice(r.Subs, func(i, j int) bool { return r.Subs[i].ID < r.Subs[j].ID })
	return r, nil
}

func seasonID(id string) (string, int64, string, bool) { return season.ParseRunID(id) }

// Generations returns the run's finished generations.
func (r *Run) Generations() []proj.Generation {
	var out []proj.Generation
	for _, g := range r.State.Generations() {
		if g.Ended {
			out = append(out, g)
		}
	}
	return out
}

// Genome finds a genome of the run by ID.
func (r *Run) Genome(id string) (evolution.Genome, bool) {
	for _, a := range r.State.Agents() {
		if a.GenomeID == id {
			var g evolution.Genome
			if json.Unmarshal(a.Genome, &g) == nil {
				return g, true
			}
		}
	}
	return evolution.Genome{}, false
}

// Provenance is the block every export starts with.
type Provenance struct {
	Season        string
	Generation    int     // the last generation the genome lived in
	Rank, Of      int     // its fitness rank in that generation (0: unknown)
	HeldoutRate   float64 // -1: never evaluated
	CostPerMerged float64 // credits per merged ticket, over the genome's agents
	Parents       []string
}

// Provenance computes a genome's provenance in this run.
func (r *Run) Provenance(genomeID string) Provenance {
	p := Provenance{Season: r.ID, HeldoutRate: -1, Parents: []string{}}
	agents := map[string]bool{}
	for _, a := range r.State.Agents() {
		if a.GenomeID == genomeID {
			agents[a.ID] = true
			p.Parents = append([]string{}, a.Parents...)
		}
	}
	var m proj.Metrics
	for _, g := range r.Generations() {
		type fit struct {
			id string
			f  int64
		}
		var fits []fit
		in := false
		for id, f := range g.Stats.AgentFitness {
			fits = append(fits, fit{id, f})
			in = in || agents[id]
		}
		if !in {
			continue
		}
		sort.Slice(fits, func(i, j int) bool {
			return fits[i].f > fits[j].f || (fits[i].f == fits[j].f && fits[i].id < fits[j].id)
		})
		p.Generation, p.Of = g.Generation, len(fits)
		for i, f := range fits {
			if agents[f.id] {
				p.Rank = i + 1
				break
			}
		}
		for id := range agents {
			m.Add(r.State.AgentMetrics(id, g.Generation))
		}
	}
	m = m.Finish()
	p.CostPerMerged = m.CostPerMerged
	if h, ok := r.Heldout[genomeID]; ok && h[0] > 0 {
		p.HeldoutRate = float64(h[1]) / float64(h[0])
	}
	return p
}

// repoName names the project in exports (the season name).
func (r *Run) repoName() string {
	if r.Season != "" {
		return r.Season
	}
	return strings.SplitN(r.ID, "-", 2)[0]
}
