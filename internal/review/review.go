// Package review runs peer review: reviewer selection, the read-only review
// session, bug claims and their settlement (docs/judge.md, "Review").
package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"

	"gauntlet/internal/events"
	"gauntlet/internal/judge"
	"gauntlet/internal/runtime"
)

// Candidate is an agent that might review.
type Candidate struct {
	ID      string
	Family  string // model family
	Lineage string // root seed genome
	Alive   bool
	Busy    bool
}

// SelectReviewer picks a reviewer with the seeded RNG among alive, idle
// agents other than the author and the excluded IDs (the author's
// subcontractors and its race group). It prefers a different model family,
// then a different lineage. ok is false when nobody is eligible.
func SelectReviewer(author Candidate, candidates []Candidate, exclude []string, rng *rand.Rand) (string, bool) {
	skip := map[string]bool{author.ID: true}
	for _, id := range exclude {
		skip[id] = true
	}
	var otherFamily, otherLineage, rest []string
	for _, c := range candidates {
		if !c.Alive || c.Busy || skip[c.ID] {
			continue
		}
		switch {
		case c.Family != author.Family:
			otherFamily = append(otherFamily, c.ID)
		case c.Lineage != author.Lineage:
			otherLineage = append(otherLineage, c.ID)
		default:
			rest = append(rest, c.ID)
		}
	}
	for _, tier := range [][]string{otherFamily, otherLineage, rest} {
		if len(tier) > 0 {
			sort.Strings(tier)
			return tier[rng.Intn(len(tier))], true
		}
	}
	return "", false
}

// Comment is a non-binding review comment.
type Comment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

// Claim is a bug claim as submitted.
type Claim struct {
	Title       string `json:"title"`
	Explanation string `json:"explanation"`
	ReproTest   string `json:"repro_test"`
}

// Review is a parsed submit_review.
type Review struct {
	Verdict  string    `json:"verdict"`
	Comments []Comment `json:"comments"`
	Claims   []Claim   `json:"bug_claims"`
}

// Limits from docs/judge.md.
const (
	maxComments    = 20
	maxClaims      = 3
	maxCommentText = 500
	maxClaimTitle  = 80
	maxExplanation = 1000
)

// ParseReview validates a submit_review payload. Extra comments and claims
// are dropped and over-long texts truncated; a repro test is kept whole so
// verification can reject it. valid is false for anything that is not a
// review in valid format (no fee is paid then).
func ParseReview(raw json.RawMessage) (Review, bool) {
	var r Review
	if len(raw) == 0 || json.Unmarshal(raw, &r) != nil {
		return Review{}, false
	}
	if r.Verdict != "approve" && r.Verdict != "request_changes" {
		return Review{}, false
	}
	if len(r.Comments) > maxComments {
		r.Comments = r.Comments[:maxComments]
	}
	if len(r.Claims) > maxClaims {
		r.Claims = r.Claims[:maxClaims]
	}
	for i := range r.Comments {
		r.Comments[i].Text = truncate(r.Comments[i].Text, maxCommentText)
	}
	for i := range r.Claims {
		r.Claims[i].Title = truncate(r.Claims[i].Title, maxClaimTitle)
		r.Claims[i].Explanation = truncate(r.Claims[i].Explanation, maxExplanation)
	}
	return r, true
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// SessionRequest is one review session to run.
type SessionRequest struct {
	ReviewerID string
	Attempt    judge.Attempt
	Ticket     runtime.TicketView
	Context    string // diff (wrapped as untrusted) and visible results
	Budget     int64
}

// Session runs a reviewer's read-only session and returns the raw
// submit_review input (nil if the reviewer never submitted).
type Session interface {
	Review(ctx context.Context, req SessionRequest) (json.RawMessage, error)
}

// Verifier decides bug claims (judge.Judge in Arena mode).
type Verifier interface {
	VerifyClaim(ctx context.Context, a judge.Attempt, c judge.BugClaim) (bool, string, error)
}

// Settler moves the money (market.Market).
type Settler interface {
	PayReviewFee(ctx context.Context, reviewerID, ticketID string) error
	SettleBugClaim(ctx context.Context, attemptID, reviewerID string) error
	ChargeClaimFee(ctx context.Context, reviewerID, claimID string) error
	ReviewBudget(bounty int64) int64
}

// Request is one attempt to review.
type Request struct {
	Attempt        judge.Attempt
	Author         Candidate
	Candidates     []Candidate
	Exclude        []string
	Ticket         runtime.TicketView
	Bounty         int64
	Diff           string
	VisibleResults string
}

// Outcome is the result of a review.
type Outcome struct {
	ReviewerID string
	Skipped    bool // nobody was eligible: treated as approved, no fee
	Verdict    string
	Comments   []Comment
	// Verified is the first verified bug claim; the attempt has then failed
	// with AttemptFailed{bug_claim} and been settled.
	Verified *judge.BugClaim
	// Disputed are claims the author disputed (Workspace): neither verified
	// nor rejected until the user decides (ResolveDisputed).
	Disputed []Disputed
}

// DisputedError is returned by a Verifier when the author disputes a claim
// that reproduces: the user decides (docs/workspace.md, "Bug claims").
type DisputedError struct{ Reason string }

func (e *DisputedError) Error() string { return "the author disputes the claim: " + e.Reason }

// Disputed is a claim waiting for the user.
type Disputed struct {
	Claim        judge.BugClaim
	AuthorReason string
}

// ResolveDisputed settles a disputed claim with the user's decision: a
// valid bug is verified (the attempt fails with bug_claim and the reviewer
// is paid); otherwise it is rejected and the claim fee is charged.
func (r *Reviewer) ResolveDisputed(ctx context.Context, attemptID string, c judge.BugClaim, valid bool) error {
	if !valid {
		if err := r.record(ctx, events.ActorUser, events.BugClaimRejected{ClaimID: c.ID, Reason: "the user found it is not a bug"}); err != nil {
			return err
		}
		return r.settler.ChargeClaimFee(ctx, c.ReviewerID, c.ID)
	}
	if err := r.record(ctx, events.ActorUser, events.BugClaimVerified{ClaimID: c.ID, Reason: "the user confirmed the bug"}); err != nil {
		return err
	}
	if err := r.record(ctx, events.ActorSystem, events.AttemptFailed{AttemptID: attemptID, Reason: "bug_claim"}); err != nil {
		return err
	}
	return r.settler.SettleBugClaim(ctx, attemptID, c.ReviewerID)
}

// Reviewer runs the review step for attempts that passed the gate.
type Reviewer struct {
	session  Session
	verifier Verifier
	settler  Settler
	rec      events.Recorder
	rng      *rand.Rand
}

// NewReviewer returns a Reviewer. rng is the season's seeded RNG.
func NewReviewer(s Session, v Verifier, st Settler, rec events.Recorder, rng *rand.Rand) *Reviewer {
	return &Reviewer{session: s, verifier: v, settler: st, rec: rec, rng: rng}
}

func (r *Reviewer) record(ctx context.Context, actor string, p events.Payload) error {
	if err := r.rec.Record(ctx, actor, p); err != nil {
		return fmt.Errorf("review: record %s: %w", p.EventType(), err)
	}
	return nil
}

// Review selects a reviewer, runs the session, pays the fee for a review in
// valid format, and verifies every bug claim: verified claims fail the
// attempt and pay the reviewer; rejected claims cost the claim fee.
func (r *Reviewer) Review(ctx context.Context, req Request) (Outcome, error) {
	a := req.Attempt
	reviewer, ok := SelectReviewer(req.Author, req.Candidates, req.Exclude, r.rng)
	if !ok {
		err := r.record(ctx, events.ActorSystem, events.ReviewSubmitted{AttemptID: a.ID, Verdict: "approve"})
		return Outcome{Skipped: true, Verdict: "approve"}, err
	}
	if err := r.record(ctx, events.ActorSystem, events.ReviewAssigned{AttemptID: a.ID, ReviewerID: reviewer}); err != nil {
		return Outcome{}, err
	}
	context := "The author's diff:\n" + runtime.WrapUntrusted(req.Diff)
	if req.VisibleResults != "" {
		context += "\n\nVisible test results on this change:\n" + req.VisibleResults
	}
	raw, err := r.session.Review(ctx, SessionRequest{ReviewerID: reviewer, Attempt: a, Ticket: req.Ticket,
		Context: context, Budget: r.settler.ReviewBudget(req.Bounty)})
	if err != nil {
		return Outcome{}, err
	}
	rv, valid := ParseReview(raw)
	if !valid {
		rv = Review{Verdict: "approve"} // no usable review: approve, no fee
	}
	actor := events.AgentActor(reviewer)
	if err := r.record(ctx, actor, events.ReviewSubmitted{AttemptID: a.ID, ReviewerID: reviewer, Verdict: rv.Verdict,
		CommentsCount: len(rv.Comments), ClaimsCount: len(rv.Claims)}); err != nil {
		return Outcome{}, err
	}
	if valid {
		if err := r.settler.PayReviewFee(ctx, reviewer, a.TicketID); err != nil {
			return Outcome{}, err
		}
	}
	out := Outcome{ReviewerID: reviewer, Verdict: rv.Verdict, Comments: rv.Comments}
	claims := make([]judge.BugClaim, len(rv.Claims))
	for i, c := range rv.Claims {
		claims[i] = judge.BugClaim{ID: fmt.Sprintf("%s-c%d", a.ID, i+1), ReviewerID: reviewer,
			Title: c.Title, Explanation: c.Explanation, ReproTest: c.ReproTest}
		if err := r.record(ctx, actor, events.BugClaimSubmitted{ClaimID: claims[i].ID, AttemptID: a.ID, ReviewerID: reviewer}); err != nil {
			return Outcome{}, err
		}
	}
	for i := range claims {
		c := claims[i]
		ok, reason, err := r.verifier.VerifyClaim(ctx, a, c)
		var disputed *DisputedError
		if errors.As(err, &disputed) {
			out.Disputed = append(out.Disputed, Disputed{Claim: c, AuthorReason: disputed.Reason})
			continue
		}
		if err != nil {
			return Outcome{}, err
		}
		if !ok {
			if err := r.record(ctx, events.ActorSystem, events.BugClaimRejected{ClaimID: c.ID, Reason: reason}); err != nil {
				return Outcome{}, err
			}
			if err := r.settler.ChargeClaimFee(ctx, reviewer, c.ID); err != nil {
				return Outcome{}, err
			}
			continue
		}
		if err := r.record(ctx, events.ActorSystem, events.BugClaimVerified{ClaimID: c.ID, Reason: reason}); err != nil {
			return Outcome{}, err
		}
		if out.Verified == nil {
			out.Verified = &c
		}
	}
	if out.Verified != nil {
		if err := r.record(ctx, events.ActorSystem, events.AttemptFailed{AttemptID: a.ID, Reason: "bug_claim"}); err != nil {
			return Outcome{}, err
		}
		if err := r.settler.SettleBugClaim(ctx, a.ID, reviewer); err != nil {
			return Outcome{}, err
		}
	}
	return out, nil
}

// CommentsFeedback renders comments for the author's revise turn (the
// caller wraps them as untrusted content).
func CommentsFeedback(comments []Comment) string {
	var b strings.Builder
	for _, c := range comments {
		if c.Line > 0 {
			fmt.Fprintf(&b, "- %s:%d: %s\n", c.Path, c.Line, c.Text)
		} else {
			fmt.Fprintf(&b, "- %s: %s\n", c.Path, c.Text)
		}
	}
	return b.String()
}
