package events

import (
	"encoding/json"
	"errors"
)

// RawJSON is an arbitrary JSON value embedded in a payload.
type RawJSON = json.RawMessage

// Violation is one static-check failure.
type Violation struct {
	Rule   string `json:"rule"`
	Path   string `json:"path"`
	Detail string `json:"detail"`
}

// StaticCheckFailed lists static-check violations for an attempt.
type StaticCheckFailed struct {
	AttemptID  string      `json:"attempt_id"`
	Violations []Violation `json:"violations"`
}

// TestCounts are pass/fail counts for one test set.
type TestCounts struct {
	Passed int `json:"passed"`
	Failed int `json:"failed"`
}

// GateRun records one gate execution.
type GateRun struct {
	AttemptID  string     `json:"attempt_id"`
	Passed     bool       `json:"passed"`
	Visible    TestCounts `json:"visible"`
	Hidden     TestCounts `json:"hidden"`
	Retry      int        `json:"retry"`
	DurationMS int64      `json:"duration_ms"`
}

// ReviewAssigned records reviewer selection.
type ReviewAssigned struct {
	AttemptID  string `json:"attempt_id"`
	ReviewerID string `json:"reviewer_id"`
}

// ReviewSubmitted records a review verdict.
type ReviewSubmitted struct {
	AttemptID     string `json:"attempt_id"`
	ReviewerID    string `json:"reviewer_id"`
	Verdict       string `json:"verdict"`
	CommentsCount int    `json:"comments_count"`
	ClaimsCount   int    `json:"claims_count"`
}

// Validate implements Validator.
func (p ReviewSubmitted) Validate() error {
	return oneOf("verdict", p.Verdict, "approve", "request_changes")
}

// BugClaimSubmitted records a reviewer's bug claim.
type BugClaimSubmitted struct {
	ClaimID    string `json:"claim_id"`
	AttemptID  string `json:"attempt_id"`
	ReviewerID string `json:"reviewer_id"`
}

// BugClaimVerified records a verified bug claim.
type BugClaimVerified struct {
	ClaimID string `json:"claim_id"`
	Reason  string `json:"reason"`
}

// BugClaimRejected records a rejected bug claim.
type BugClaimRejected struct {
	ClaimID string `json:"claim_id"`
	Reason  string `json:"reason"`
}

// MergeConflict records a rebase conflict.
type MergeConflict struct {
	AttemptID string   `json:"attempt_id"`
	Files     []string `json:"files"`
}

// MergeSucceeded records a successful squash merge.
type MergeSucceeded struct {
	AttemptID string `json:"attempt_id"`
	TicketID  string `json:"ticket_id"`
	Commit    string `json:"commit"`
}

// RegressionRun records a post-merge regression run.
type RegressionRun struct {
	Commit       string   `json:"commit"`
	Passed       int      `json:"passed"`
	Failed       int      `json:"failed"`
	NewlyFailing []string `json:"newly_failing"`
}

// FlakyTestDetected records a quarantined flaky test.
type FlakyTestDetected struct {
	TestID string `json:"test_id"`
	Commit string `json:"commit"`
}

// EscapedBugDetected records a group of newly failing tests.
type EscapedBugDetected struct {
	BugID      string   `json:"bug_id"`
	Tests      []string `json:"tests"`
	GoodCommit string   `json:"good_commit"`
	BadCommit  string   `json:"bad_commit"`
}

// BugAttributed records which attempt introduced an escaped bug.
type BugAttributed struct {
	BugID     string `json:"bug_id"`
	AttemptID string `json:"attempt_id"`
	AgentID   string `json:"agent_id"`
	Commit    string `json:"commit"`
	Method    string `json:"method"`
}

// Validate implements Validator.
func (p BugAttributed) Validate() error {
	return oneOf("method", p.Method, "direct", "bisect", "user_report")
}

// SubcontractPosted records a new subcontract.
type SubcontractPosted struct {
	SubID               string `json:"sub_id"`
	ContractorAttemptID string `json:"contractor_attempt_id"`
	SubTicketID         string `json:"sub_ticket_id"`
	MaxPrice            int64  `json:"max_price"`
}

// SubcontractAwarded records the subcontract winner.
type SubcontractAwarded struct {
	SubID   string `json:"sub_id"`
	AgentID string `json:"agent_id"`
	Price   int64  `json:"price"`
}

// SubcontractSettled records the subcontract outcome.
type SubcontractSettled struct {
	SubID    string `json:"sub_id"`
	Accepted bool   `json:"accepted"`
	Reason   string `json:"reason"`
}

// UserRequestReceived records a Workspace request.
type UserRequestReceived struct {
	RequestID string `json:"request_id"`
	Text      string `json:"text"`
}

// Validate implements Validator.
func (p UserRequestReceived) Validate() error {
	if n := len([]rune(p.Text)); n == 0 || n > 4000 {
		return errors.New("text must be 1..4000 characters")
	}
	return nil
}

// TicketDraft is the ticket writer's proposal.
type TicketDraft struct {
	Title              string   `json:"title"`
	Description        string   `json:"description"`
	AcceptanceCriteria []string `json:"acceptance_criteria"`
	Difficulty         int      `json:"difficulty"`
	Bounty             int64    `json:"bounty"`
}

// TicketDraftProposed records a draft for the user to confirm.
type TicketDraftProposed struct {
	RequestID string      `json:"request_id"`
	Draft     TicketDraft `json:"draft"`
}

// UserDecision records the user's accept/reject decision.
type UserDecision struct {
	AttemptID string `json:"attempt_id"`
	Decision  string `json:"decision"`
	Reason    string `json:"reason"`
}

// Validate implements Validator.
func (p UserDecision) Validate() error {
	if p.Decision == "reject" && p.Reason == "" {
		return errors.New("a reason is required to reject")
	}
	return oneOf("decision", p.Decision, "accept", "reject")
}

// UserBugReport records a user's bug report on a merged ticket.
type UserBugReport struct {
	TicketID string `json:"ticket_id"`
	Text     string `json:"text"`
}
