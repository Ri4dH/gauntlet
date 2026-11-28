// Package proj folds the event log into the read models served by the API
// and drawn by the UI (docs/architecture.md, "Projections"): the season
// header, AgentView, TicketBoard, AttemptView, the leaderboard, the lineage
// and GenerationStats. Everything is derived from events, so a replayed log
// gives exactly the same views as a live run.
package proj

import (
	"encoding/json"
	"sync"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/ledger"
	"gauntlet/internal/market"
)

// Season is the header: which season, where it is, what it has spent.
type Season struct {
	ID           string  `json:"season_id"`
	Mode         string  `json:"mode"`
	Seed         int64   `json:"seed"`
	Control      string  `json:"control"`
	ConfigHash   string  `json:"config_hash"`
	Generation   int     `json:"generation"`
	Round        int     `json:"round"`
	Started      bool    `json:"started"`
	Ended        bool    `json:"ended"`
	EndReason    string  `json:"end_reason,omitempty"`
	SpendCredits int64   `json:"spend_credits"`
	SpendUSD     float64 `json:"spend_usd"`
	LastSeq      int64   `json:"last_seq"`
}

// Metrics are the agent metrics of docs/economy.md, for one scope.
type Metrics struct {
	TicketsMerged             int     `json:"tickets_merged"`
	Attempts                  int     `json:"attempts"`
	MergeRate                 float64 `json:"merge_rate"`
	EscapedBugs               int     `json:"escaped_bugs"`
	EscapedPerMerged          float64 `json:"escaped_per_merged"`
	BugsCaught                int     `json:"bugs_caught"`
	TokensTotal               int64   `json:"tokens_total"`
	CostTotal                 int64   `json:"cost_total"`
	CostTotalUSD              float64 `json:"cost_total_usd"`
	CostPerMerged             float64 `json:"cost_per_merged"`
	CostPerMergedUSD          float64 `json:"cost_per_merged_usd"`
	Profit                    int64   `json:"profit"`
	RoundsSurvived            int     `json:"rounds_survived"`
	GenerationsSurvived       int     `json:"generations_survived"`
	SubcontractsGiven         int     `json:"subcontracts_given"`
	SubcontractsTaken         int     `json:"subcontracts_taken"`
	SubcontractsAccepted      int     `json:"-"`
	SubcontractAcceptanceRate float64 `json:"subcontract_acceptance_rate"`
}

// add sums the counters of o into m (rates are recomputed by finish).
func (m *Metrics) add(o Metrics) {
	m.TicketsMerged += o.TicketsMerged
	m.Attempts += o.Attempts
	m.EscapedBugs += o.EscapedBugs
	m.BugsCaught += o.BugsCaught
	m.TokensTotal += o.TokensTotal
	m.CostTotal += o.CostTotal
	m.Profit += o.Profit
	m.RoundsSurvived += o.RoundsSurvived
	m.GenerationsSurvived += o.GenerationsSurvived
	m.SubcontractsGiven += o.SubcontractsGiven
	m.SubcontractsTaken += o.SubcontractsTaken
	m.SubcontractsAccepted += o.SubcontractsAccepted
}

// finish computes the derived rates.
func (m Metrics) finish() Metrics {
	merged := float64(max(1, m.TicketsMerged))
	if m.Attempts > 0 {
		m.MergeRate = float64(m.TicketsMerged) / float64(m.Attempts)
	}
	m.EscapedPerMerged = float64(m.EscapedBugs) / merged
	m.CostTotalUSD = ledger.CreditsToUSD(m.CostTotal)
	m.CostPerMerged = float64(m.CostTotal) / merged
	m.CostPerMergedUSD = m.CostPerMerged / ledger.CreditsPerUSD
	if m.SubcontractsTaken > 0 {
		m.SubcontractAcceptanceRate = float64(m.SubcontractsAccepted) / float64(m.SubcontractsTaken)
	}
	return m
}

// Agent states shown by the UI.
const (
	AgentIdle           = "idle"
	AgentBidding        = "bidding"
	AgentWorking        = "working"
	AgentReviewing      = "reviewing"
	AgentSubcontracting = "subcontracting"
	AgentEliminated     = "eliminated"
)

// Agent is AgentView.
type Agent struct {
	ID                   string          `json:"id"`
	Name                 string          `json:"name"`
	Slot                 int             `json:"slot"`
	GenomeID             string          `json:"genome_id"`
	Genome               json.RawMessage `json:"genome"`
	Parents              []string        `json:"parent_genome_ids"`
	Model                string          `json:"model"`
	Runtime              string          `json:"runtime"`
	GenerationBorn       int             `json:"generation_born"`
	Lineage              string          `json:"lineage"`
	Alive                bool            `json:"alive"`
	State                string          `json:"state"`
	EliminatedReason     string          `json:"eliminated_reason,omitempty"`
	EliminatedGeneration int             `json:"eliminated_generation,omitempty"`
	Balance              int64           `json:"balance"`
	CurrentAttempt       string          `json:"current_attempt,omitempty"`
	Season               Metrics         `json:"stats"`
	Generation           Metrics         `json:"generation_stats"`
}

// Bid is one row of a ticket's bids table.
type Bid struct {
	AgentID    string  `json:"agent_id"`
	Round      int     `json:"round"`
	Price      int64   `json:"price,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
	EstTokens  int64   `json:"est_tokens,omitempty"`
	Rationale  string  `json:"rationale,omitempty"`
	Declined   string  `json:"declined,omitempty"`
	Effective  float64 `json:"effective_price,omitempty"`
	Won        bool    `json:"won"`
}

// Ticket is one ticket on the board, for the current generation.
type Ticket struct {
	ID                 string   `json:"id"`
	Kind               string   `json:"kind"`
	Title              string   `json:"title"`
	Description        string   `json:"description,omitempty"`
	AcceptanceCriteria []string `json:"acceptance_criteria"`
	Difficulty         int      `json:"difficulty"`
	Bounty             int64    `json:"bounty"`
	Deps               []string `json:"deps"`
	State              string   `json:"state"`
	Reopened           int      `json:"reopened"`
	Escalations        int      `json:"escalations"`
	Assignees          []string `json:"assignees"`
	Bids               []Bid    `json:"bids"`
	Attempts           []string `json:"attempts"`
	MergedAttempt      string   `json:"merged_attempt,omitempty"`
	MergeCommit        string   `json:"merge_commit,omitempty"`
	SourceBugID        string   `json:"source_bug_id,omitempty"`
	ParentAttemptID    string   `json:"parent_attempt_id,omitempty"`
	Generation         int      `json:"generation"`
}

// Step is one AttemptProgress entry.
type Step struct {
	Step  int    `json:"step"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
}

// Gate is one GateRun.
type Gate struct {
	Passed  bool              `json:"passed"`
	Visible events.TestCounts `json:"visible"`
	Hidden  events.TestCounts `json:"hidden"`
	Retry   int               `json:"retry"`
}

// Claim is a bug claim and how it was resolved.
type Claim struct {
	ID     string `json:"claim_id"`
	Status string `json:"status"` // submitted | verified | rejected
	Reason string `json:"reason,omitempty"`
}

// Review is the review of an attempt.
type Review struct {
	ReviewerID    string  `json:"reviewer_id,omitempty"`
	Verdict       string  `json:"verdict,omitempty"`
	CommentsCount int     `json:"comments_count"`
	ClaimsCount   int     `json:"claims_count"`
	Claims        []Claim `json:"claims"`
}

// Attempt states.
const (
	AttemptWorking   = "working"
	AttemptSubmitted = "submitted"
	AttemptGating    = "gating"
	AttemptInReview  = "in_review"
	AttemptQueued    = "queued"
	AttemptMerged    = "merged"
	AttemptFailed    = "failed"
	AttemptCancelled = "cancelled"
)

// Attempt is AttemptView.
type Attempt struct {
	ID            string             `json:"id"`
	TicketID      string             `json:"ticket_id"`
	AgentID       string             `json:"agent_id"`
	Runtime       string             `json:"runtime"`
	RaceGroup     string             `json:"race_group,omitempty"`
	Generation    int                `json:"generation"`
	Round         int                `json:"round"`
	BudgetCredits int64              `json:"budget_credits"`
	IsSub         bool               `json:"is_sub"`
	State         string             `json:"state"`
	FailReason    string             `json:"fail_reason,omitempty"`
	CancelReason  string             `json:"cancel_reason,omitempty"`
	Steps         []Step             `json:"steps"`
	Submissions   int                `json:"submissions"`
	Summary       string             `json:"summary,omitempty"`
	FilesChanged  int                `json:"files_changed"`
	LinesAdded    int                `json:"lines_added"`
	LinesRemoved  int                `json:"lines_removed"`
	BaseCommit    string             `json:"base_commit,omitempty"`
	HeadCommit    string             `json:"head_commit,omitempty"`
	MergeCommit   string             `json:"merge_commit,omitempty"`
	Gates         []Gate             `json:"gates"`
	Violations    []events.Violation `json:"violations"`
	Conflicts     []string           `json:"conflicts"`
	Review        *Review            `json:"review,omitempty"`
	Subcontracts  []string           `json:"subcontracts"`
	Tokens        int64              `json:"tokens"`
	Cost          int64              `json:"cost"`
}

// Subcontract is one subcontract.
type Subcontract struct {
	ID                  string `json:"sub_id"`
	ContractorAttemptID string `json:"contractor_attempt_id"`
	SubTicketID         string `json:"sub_ticket_id"`
	MaxPrice            int64  `json:"max_price"`
	AgentID             string `json:"agent_id,omitempty"`
	Price               int64  `json:"price,omitempty"`
	Settled             bool   `json:"settled"`
	Accepted            bool   `json:"accepted"`
	Reason              string `json:"reason,omitempty"`
}

// Generation is one GenerationStats row.
type Generation struct {
	Generation int                    `json:"generation"`
	BaseCommit string                 `json:"base_commit"`
	Rounds     int                    `json:"rounds"`
	Ended      bool                   `json:"ended"`
	Stats      events.GenerationStats `json:"stats"`
}

// State is the folded event log. It is safe for concurrent use: Apply takes
// the write lock, the readers (in views.go) the read lock.
type State struct {
	mu          sync.RWMutex
	season      Season
	agents      map[string]*Agent
	agentGen    map[string]map[int]*Metrics // agent -> generation -> metrics
	tickets     map[string]*Ticket
	ticketOrder []string
	attempts    map[string]*Attempt
	subs        map[string]*Subcontract
	claims      map[string]string // claim -> attempt
	claimBy     map[string]string // claim -> reviewer
	generations []*Generation
	lineage     *evolution.Lineage
	balances    *ledger.Balances
	fitness     map[int]*market.Fitness
	bidding     map[string]bool
}

// New returns an empty state.
func New() *State {
	return &State{agents: map[string]*Agent{}, agentGen: map[string]map[int]*Metrics{}, tickets: map[string]*Ticket{},
		attempts: map[string]*Attempt{}, subs: map[string]*Subcontract{}, claims: map[string]string{},
		claimBy: map[string]string{}, lineage: evolution.NewLineage(), balances: ledger.NewBalances(),
		fitness: map[int]*market.Fitness{}, bidding: map[string]bool{}}
}

// Build folds a slice of events into a new state.
func Build(evs []events.Event) *State {
	s := New()
	for _, e := range evs {
		s.Apply(e)
	}
	return s
}

// LastSeq returns the sequence number of the last applied event.
func (s *State) LastSeq() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.season.LastSeq
}
