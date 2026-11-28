package events

import (
	"errors"
	"fmt"
)

// This file holds the season, agent, ticket, market, ledger, attempt and
// metering payloads. Judge, review, subcontract and workspace payloads are in
// types_judge.go. Names follow docs/architecture.md exactly.

// SeasonStarted marks the beginning of a season.
type SeasonStarted struct {
	SeasonID   string `json:"season_id"`
	Mode       string `json:"mode"`
	Seed       int64  `json:"seed"`
	Control    string `json:"control"`
	ConfigHash string `json:"config_hash"`
}

// Validate implements Validator.
func (p SeasonStarted) Validate() error {
	if p.SeasonID == "" {
		return errors.New("season_id is required")
	}
	if err := oneOf("mode", p.Mode, "arena", "workspace"); err != nil {
		return err
	}
	return oneOf("control", p.Control, "none", "respawn", "static")
}

// SeasonEnded marks the end of a season.
type SeasonEnded struct {
	Reason string `json:"reason"`
}

// Validate implements Validator.
func (p SeasonEnded) Validate() error {
	return oneOf("reason", p.Reason, "completed", "budget_cap", "all_bankrupt", "stopped")
}

// GenerationStarted marks the beginning of a generation.
type GenerationStarted struct {
	Generation int      `json:"generation"`
	BaseCommit string   `json:"base_commit"`
	TicketIDs  []string `json:"ticket_ids"`
}

// GenerationStats are the headline numbers recorded at generation end.
// Cost figures are in credits unless the name ends in _usd.
type GenerationStats struct {
	Completion                 float64          `json:"completion"`
	TicketsMerged              int              `json:"tickets_merged"`
	CostPerMergedTicket        float64          `json:"cost_per_merged_ticket"`
	EscapedBugsPerMergedTicket float64          `json:"escaped_bugs_per_merged_ticket"`
	TotalCostUSD               float64          `json:"total_cost_usd"`
	HeldoutPassRate            float64          `json:"heldout_pass_rate"`
	HeldoutCostPerPass         float64          `json:"heldout_cost_per_pass"`
	PopulationComposition      map[string]int   `json:"population_composition"`
	SystemCostUSD              float64          `json:"system_cost_usd"`
	AgentBalances              map[string]int64 `json:"agent_balances,omitempty"`
	AgentFitness               map[string]int64 `json:"agent_fitness,omitempty"`
}

// GenerationEnded marks the end of a generation.
type GenerationEnded struct {
	Generation int             `json:"generation"`
	Stats      GenerationStats `json:"stats"`
}

// RoundStarted marks the beginning of a round.
type RoundStarted struct {
	Round int `json:"round"`
}

// RoundEnded marks the end of a round (the barrier).
type RoundEnded struct {
	Round int `json:"round"`
}

// AgentSpawned records a new agent and its full genome. Genome is kept as
// raw JSON so this package does not depend on internal/evolution.
type AgentSpawned struct {
	AgentID         string   `json:"agent_id"`
	Name            string   `json:"name"`
	Slot            int      `json:"slot"`
	GenomeID        string   `json:"genome_id"`
	Genome          RawJSON  `json:"genome"`
	ParentGenomeIDs []string `json:"parent_genome_ids"`
}

// Validate implements Validator.
func (p AgentSpawned) Validate() error {
	if p.AgentID == "" || p.GenomeID == "" || len(p.Genome) == 0 {
		return errors.New("agent_id, genome_id and genome are required")
	}
	return nil
}

// Mutation is one trait change applied during breeding.
type Mutation struct {
	Trait string  `json:"trait"`
	From  RawJSON `json:"from"`
	To    RawJSON `json:"to"`
}

// GenomeBred records how a child genome was produced.
type GenomeBred struct {
	GenomeID        string            `json:"genome_id"`
	ParentGenomeIDs []string          `json:"parent_genome_ids"`
	Crossover       map[string]string `json:"crossover"`
	Mutations       []Mutation        `json:"mutations"`
	ChangeNote      string            `json:"change_note"`
}

// AgentBankrupt records a bankruptcy.
type AgentBankrupt struct {
	AgentID string `json:"agent_id"`
	Balance int64  `json:"balance"`
}

// AgentEliminated records an elimination.
type AgentEliminated struct {
	AgentID string `json:"agent_id"`
	Reason  string `json:"reason"`
	Rank    int    `json:"rank"`
	Fitness int64  `json:"fitness"`
}

// Validate implements Validator.
func (p AgentEliminated) Validate() error {
	return oneOf("reason", p.Reason, "bankrupt", "bottom_rank")
}

// TicketCreated records a new ticket.
type TicketCreated struct {
	TicketID        string   `json:"ticket_id"`
	Kind            string   `json:"kind"`
	Title           string   `json:"title"`
	Difficulty      int      `json:"difficulty"`
	Bounty          int64    `json:"bounty"`
	Deps            []string `json:"deps"`
	ParentAttemptID string   `json:"parent_attempt_id,omitempty"`
	SourceBugID     string   `json:"source_bug_id,omitempty"`
	// Description and AcceptanceCriteria make the log self-contained for
	// replay (ticket detail). Sub tickets leave them out: their text was
	// written by an agent.
	Description        string   `json:"description,omitempty"`
	AcceptanceCriteria []string `json:"acceptance_criteria,omitempty"`
}

// Validate implements Validator.
func (p TicketCreated) Validate() error {
	if p.TicketID == "" {
		return errors.New("ticket_id is required")
	}
	if p.Difficulty < 1 || p.Difficulty > 5 {
		return fmt.Errorf("difficulty %d out of 1..5", p.Difficulty)
	}
	if p.Bounty <= 0 {
		return errors.New("bounty must be > 0")
	}
	return oneOf("kind", p.Kind, "feature", "fix", "sub")
}

// TicketOpened records that a ticket's dependencies are all merged.
type TicketOpened struct {
	TicketID string `json:"ticket_id"`
}

// BountyEscalated records a bounty increase after a round with no bids.
type BountyEscalated struct {
	TicketID   string `json:"ticket_id"`
	Bounty     int64  `json:"bounty"`
	Escalation int    `json:"escalation"`
}

// TicketUnassignable records that a ticket ran out of escalations.
type TicketUnassignable struct {
	TicketID string `json:"ticket_id"`
}

// TicketReopened records that a ticket returns to the board.
type TicketReopened struct {
	TicketID string `json:"ticket_id"`
	Reason   string `json:"reason"`
}

// TicketMerged records the merge of a ticket.
type TicketMerged struct {
	TicketID  string `json:"ticket_id"`
	AttemptID string `json:"attempt_id"`
	Commit    string `json:"commit"`
}

// BidSubmitted records a valid bid.
type BidSubmitted struct {
	TicketID   string  `json:"ticket_id"`
	AgentID    string  `json:"agent_id"`
	Price      int64   `json:"price"`
	Confidence float64 `json:"confidence"`
	EstTokens  int64   `json:"est_tokens"`
	Rationale  string  `json:"rationale"`
}

// BidDeclined records a missing or rejected bid.
type BidDeclined struct {
	TicketID string `json:"ticket_id"`
	AgentID  string `json:"agent_id"`
	Reason   string `json:"reason"`
}

// Validate implements Validator.
func (p BidDeclined) Validate() error {
	return oneOf("reason", p.Reason, "no_bid", "invalid", "low_confidence", "unaffordable")
}

// AuctionResolved records the winner(s) of a ticket auction.
type AuctionResolved struct {
	TicketID        string             `json:"ticket_id"`
	WinnerIDs       []string           `json:"winner_ids"`
	Race            bool               `json:"race"`
	EffectivePrices map[string]float64 `json:"effective_prices"`
}

// Transfer is a ledger movement. See docs/economy.md for accounts and reasons.
type Transfer struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Amount int64  `json:"amount"`
	Reason string `json:"reason"`
	Ref    string `json:"ref"`
}

// Validate implements Validator (structural rules only; the ledger enforces
// balance rules).
func (p Transfer) Validate() error {
	if p.Amount <= 0 {
		return errors.New("amount must be > 0")
	}
	if p.From == "" || p.To == "" || p.From == p.To {
		return errors.New("from and to must be distinct, non-empty accounts")
	}
	if p.Reason == "" {
		return errors.New("reason is required")
	}
	return nil
}

// AttemptStarted records the start of an attempt.
type AttemptStarted struct {
	AttemptID     string `json:"attempt_id"`
	TicketID      string `json:"ticket_id"`
	AgentID       string `json:"agent_id"`
	Runtime       string `json:"runtime"`
	BudgetCredits int64  `json:"budget_credits"`
	RaceGroup     string `json:"race_group,omitempty"`
	BaseCommit    string `json:"base_commit,omitempty"`
}

// AttemptProgress records one step of an attempt (drives the UI).
type AttemptProgress struct {
	AttemptID string `json:"attempt_id"`
	Step      int    `json:"step"`
	Kind      string `json:"kind"`
	Label     string `json:"label"`
}

// Validate implements Validator.
func (p AttemptProgress) Validate() error {
	if len([]rune(p.Label)) > 80 {
		return errors.New("label longer than 80 characters")
	}
	return oneOf("kind", p.Kind, "plan", "read", "search", "edit", "run", "test", "think",
		"subcontract", "revise", "submit")
}

// AttemptSubmitted records a submission.
type AttemptSubmitted struct {
	AttemptID    string `json:"attempt_id"`
	Summary      string `json:"summary"`
	FilesChanged int    `json:"files_changed"`
	LinesAdded   int    `json:"lines_added"`
	LinesRemoved int    `json:"lines_removed"`
	// BaseCommit..HeadCommit is the submitted change (the base moves when a
	// conflict turn rebases the attempt).
	BaseCommit string `json:"base_commit,omitempty"`
	HeadCommit string `json:"head_commit,omitempty"`
}

// AttemptFailed records a failed attempt.
type AttemptFailed struct {
	AttemptID string `json:"attempt_id"`
	Reason    string `json:"reason"`
}

// Validate implements Validator.
func (p AttemptFailed) Validate() error {
	return oneOf("reason", p.Reason, "static_check", "gate", "bug_claim", "timeout", "budget",
		"runtime_error", "merge_conflict", "user_rejected", "no_submission")
}

// AttemptCancelled records a cancelled attempt.
type AttemptCancelled struct {
	AttemptID string `json:"attempt_id"`
	Reason    string `json:"reason"`
}

// Validate implements Validator.
func (p AttemptCancelled) Validate() error {
	return oneOf("reason", p.Reason, "race_lost", "season_stopped", "contractor_ended")
}

// TokensMetered records one metered LLM call.
type TokensMetered struct {
	Account          string `json:"account"`
	AgentID          string `json:"agent_id,omitempty"`
	AttemptID        string `json:"attempt_id,omitempty"`
	Purpose          string `json:"purpose"`
	Model            string `json:"model"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	Cost             int64  `json:"cost"`
	Estimated        bool   `json:"estimated,omitempty"`
}

// Validate implements Validator.
func (p TokensMetered) Validate() error {
	if p.Cost < 0 || p.InputTokens < 0 || p.OutputTokens < 0 || p.CacheReadTokens < 0 || p.CacheWriteTokens < 0 {
		return errors.New("token counts and cost must be >= 0")
	}
	return oneOf("purpose", p.Purpose, Purposes...)
}

// Purposes are the allowed TokensMetered purposes.
var Purposes = []string{"attempt", "bid", "review", "mutator", "ticket_writer", "heldout"}

// BudgetRefused records a call refused by the meter before forwarding.
type BudgetRefused struct {
	Scope     string `json:"scope"`
	AgentID   string `json:"agent_id,omitempty"`
	AttemptID string `json:"attempt_id,omitempty"`
	Needed    int64  `json:"needed"`
	Remaining int64  `json:"remaining"`
}

// Validate implements Validator.
func (p BudgetRefused) Validate() error { return oneOf("scope", p.Scope, "attempt", "agent", "season") }

// HeldoutResult records one held-out evaluation.
type HeldoutResult struct {
	GenomeID string `json:"genome_id"`
	AgentID  string `json:"agent_id"`
	TicketID string `json:"ticket_id"`
	Passed   bool   `json:"passed"`
	Cost     int64  `json:"cost"`
}

func oneOf(field, v string, allowed ...string) error {
	for _, a := range allowed {
		if v == a {
			return nil
		}
	}
	return fmt.Errorf("%s %q is not one of %v", field, v, allowed)
}
