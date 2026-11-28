// Package runtime defines the Runtime interface that runs one attempt, and
// the types shared by the builtin and CLI runtimes.
package runtime

import (
	"context"
	"encoding/json"
	"strings"

	"gauntlet/internal/evolution"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
	"gauntlet/internal/sandbox"
)

// Runtime runs an attempt.
type Runtime interface {
	Name() string
	Run(ctx context.Context, spec AttemptSpec, sink ProgressSink) (AttemptResult, error)
}

// TicketView is what an agent may see of a ticket. It NEVER includes hidden
// tests or reference solutions.
type TicketView struct {
	ID                 string
	Title              string
	Description        string
	AcceptanceCriteria []string
	Difficulty         int
}

// Feedback kinds given on revise turns.
const (
	FeedbackGate     = "gate"
	FeedbackReview   = "review"
	FeedbackConflict = "conflict"
)

// Feedback is one block of revise-turn input. Untrusted content (anything
// another agent wrote) is wrapped before it reaches a model.
type Feedback struct {
	Kind      string
	Text      string
	Untrusted bool
}

// Workspace is the host-side view of the attempt's worktree.
type Workspace interface {
	// Root is the host path mounted at /work.
	Root() string
	// Diff returns the current diff against the attempt's base commit.
	Diff(ctx context.Context) (string, error)
}

// SubcontractRequest is the subcontract tool input (docs/economy.md).
type SubcontractRequest struct {
	Title             string   `json:"title"`
	Instructions      string   `json:"instructions"`
	Files             []string `json:"files"`
	AcceptanceCommand string   `json:"acceptance_command"`
	MaxPrice          int64    `json:"max_price"`
}

// SubcontractResult is returned to the agent once the subcontract settles.
type SubcontractResult struct {
	Accepted     bool   `json:"accepted"`
	Summary      string `json:"summary"`
	PatchApplied bool   `json:"patch_applied"`
	PatchText    string `json:"patch_text,omitempty"`
}

// ToolHost provides tools implemented outside the runtime.
type ToolHost interface {
	Subcontract(ctx context.Context, req SubcontractRequest) (SubcontractResult, error)
}

// AttemptSpec is everything a runtime needs for one attempt (or one revise
// turn of it).
type AttemptSpec struct {
	AttemptID, AgentID string
	Genome             evolution.Genome
	Ticket             TicketView
	Container          sandbox.Handle
	Workspace          Workspace
	Budget             int64 // credits
	// Price is the agreed price of the attempt (0 if none). It bounds
	// subcontract spending (subcontract_policy.max_share).
	Price    int64
	Feedback []Feedback
	Tools    ToolHost // nil hides tools that need it
	// Session continues an earlier Run of the same attempt (revise turns).
	// Nil on the first turn.
	Session *Session
	// Mode is ModeAttempt (default) or ModeReview. A review session is
	// read-only: inspection tools, visible tests only, and submit_review.
	Mode string
	// ReviewContext is the extra first-message text of a review session:
	// the author's diff (already wrapped as untrusted) and visible results.
	ReviewContext string
}

// Session modes.
const (
	ModeAttempt = ""
	ModeReview  = "review"
	// ModeHeldout is a held-out evaluation run: a normal attempt billed to
	// the system account (purpose heldout), with no market around it.
	ModeHeldout = "heldout"
)

// Session is the state a runtime carries between Run calls of one attempt:
// the conversation and runtime-specific trait state.
type Session struct {
	Messages []llm.Message
	// Data is opaque runtime state (for builtin: trait enforcement counters).
	Data any
}

// Fail reasons a runtime may report (a subset of AttemptFailed reasons).
const (
	FailNoSubmission = "no_submission"
	FailBudget       = "budget"
	FailTimeout      = "timeout"
	FailRuntimeError = "runtime_error"
)

// AttemptResult is the outcome of Run.
type AttemptResult struct {
	Submitted  bool
	Summary    string
	FailReason string
	// Session is passed back in AttemptSpec.Session for a revise turn.
	Session *Session
	// TestFirst reports whether a test file was written before the first
	// source edit (a metric for the test_first trait).
	TestFirst bool
	// Final is the raw input of the terminal tool of a review session
	// (submit_review).
	Final json.RawMessage
}

// ProgressSink receives one entry per agent step (it becomes AttemptProgress).
type ProgressSink interface {
	Progress(ctx context.Context, kind, label string) error
}

// Progress kinds (AttemptProgress.kind).
const (
	KindPlan        = "plan"
	KindRead        = "read"
	KindSearch      = "search"
	KindEdit        = "edit"
	KindRun         = "run"
	KindTest        = "test"
	KindThink       = "think"
	KindSubcontract = "subcontract"
	KindRevise      = "revise"
	KindSubmit      = "submit"
)

const untrustedOpen, untrustedClose = "<untrusted_agent_content>", "</untrusted_agent_content>"

// WrapUntrusted wraps text written by another agent. Any tag look-alikes in
// the text are defused so the content cannot close the wrapper early.
func WrapUntrusted(s string) string {
	s = strings.ReplaceAll(s, untrustedClose, "</untrusted_agent_content_>")
	s = strings.ReplaceAll(s, untrustedOpen, "<untrusted_agent_content_>")
	return untrustedOpen + "\n" + s + "\n" + untrustedClose
}

// Label shortens a progress label to the 80-character limit.
func Label(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 80 {
		return string(r[:79]) + "…"
	}
	return s
}

// MatchesTestCommand reports whether a command looks like a test run.
func MatchesTestCommand(cmd string, patterns []string) bool {
	for _, p := range patterns {
		if p != "" && strings.Contains(cmd, p) {
			return true
		}
	}
	return false
}

// ReviewBudgetKey is the meter budget key of a review session.
func ReviewBudgetKey(attemptID, reviewerID string) string {
	return "review:" + attemptID + ":" + reviewerID
}

// SubcontractAllowance is the most an attempt may spend on subcontracts in
// total: floor(max_share × price). It is 0 when subcontracting is disabled.
func SubcontractAllowance(g evolution.Genome, price int64) int64 {
	if !g.SubcontractPolicy.Enabled || price <= 0 {
		return 0
	}
	return ledger.FloorMul(g.SubcontractPolicy.MaxShare, price)
}
