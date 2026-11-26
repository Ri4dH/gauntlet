package review

import (
	"context"
	"encoding/json"
	"math/rand"
	"strings"
	"testing"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/judge"
	"gauntlet/internal/ledger"
	"gauntlet/internal/market"
	"gauntlet/internal/runtime"
)

func TestSelectReviewerPreferences(t *testing.T) {
	author := Candidate{ID: "a", Family: "anthropic", Lineage: "g1"}
	all := []Candidate{
		{ID: "same", Family: "anthropic", Lineage: "g1", Alive: true},
		{ID: "lineage", Family: "anthropic", Lineage: "g2", Alive: true},
		{ID: "family1", Family: "openai", Lineage: "g3", Alive: true},
		{ID: "family2", Family: "openai", Lineage: "g4", Alive: true},
		{ID: "busy", Family: "google", Alive: true, Busy: true},
		{ID: "dead", Family: "google", Alive: false},
		{ID: "a", Family: "google", Alive: true},
	}
	seen := map[string]bool{}
	for seed := int64(0); seed < 20; seed++ {
		id, ok := SelectReviewer(author, all, nil, rand.New(rand.NewSource(seed)))
		if !ok || !strings.HasPrefix(id, "family") {
			t.Fatalf("seed %d picked %q", seed, id)
		}
		seen[id] = true
	}
	if len(seen) != 2 {
		t.Errorf("RNG never varied the choice: %v", seen)
	}
	rng := rand.New(rand.NewSource(1))
	if id, _ := SelectReviewer(author, all, []string{"family1", "family2"}, rng); id != "lineage" {
		t.Errorf("without other families want lineage, got %q", id)
	}
	if id, _ := SelectReviewer(author, all[:1], nil, rng); id != "same" {
		t.Errorf("last resort should be same family and lineage, got %q", id)
	}
	if _, ok := SelectReviewer(author, all[4:], nil, rng); ok {
		t.Error("busy, dead and self must never review")
	}
}

func TestParseReviewDropsExtrasAndRejectsBadVerdicts(t *testing.T) {
	var comments, claims []map[string]any
	for i := 0; i < 25; i++ {
		comments = append(comments, map[string]any{"path": "a.py", "line": i, "text": strings.Repeat("x", 600)})
	}
	for i := 0; i < 5; i++ {
		claims = append(claims, map[string]any{"title": strings.Repeat("t", 100), "explanation": "e", "repro_test": "def test(): pass"})
	}
	raw, _ := json.Marshal(map[string]any{"verdict": "request_changes", "comments": comments, "bug_claims": claims})
	r, ok := ParseReview(raw)
	if !ok || len(r.Comments) != 20 || len(r.Claims) != 3 || len(r.Comments[0].Text) != 500 || len(r.Claims[0].Title) != 80 {
		t.Fatalf("review = %d comments, %d claims, ok=%v", len(r.Comments), len(r.Claims), ok)
	}
	for _, bad := range []string{``, `nope`, `{"verdict": "lgtm"}`, `{"verdict": "approve", "comments": "x"}`} {
		if _, ok := ParseReview(json.RawMessage(bad)); ok {
			t.Errorf("%q parsed as valid", bad)
		}
	}
}

type fakeSession struct{ answer string }

func (f fakeSession) Review(context.Context, SessionRequest) (json.RawMessage, error) {
	if f.answer == "" {
		return nil, nil
	}
	return json.RawMessage(f.answer), nil
}

// titleVerifier verifies claims whose title starts with "real".
type titleVerifier struct{ calls int }

func (v *titleVerifier) VerifyClaim(_ context.Context, _ judge.Attempt, c judge.BugClaim) (bool, string, error) {
	v.calls++
	if strings.HasPrefix(c.Title, "real") {
		return true, "fails on the attempt, passes on the reference", nil
	}
	return false, "also fails on the reference", nil
}

type env struct {
	ctx    context.Context
	store  *events.MemStore
	ledger *ledger.Ledger
	market *market.Market
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	store := events.NewMemStore()
	rec := events.NewWriter(store, events.Meta{SeasonID: "r", Generation: 1})
	l := ledger.New(rec)
	m := market.New(config.DefaultEconomy(), l, rec)
	if err := m.StartGeneration(ctx, []string{"author", "rev"}, []market.Ticket{{ID: "T1", Difficulty: 2}}); err != nil {
		t.Fatal(err)
	}
	if err := m.LockDeposit(ctx, "att1", "author", "T1", 6000, ""); err != nil {
		t.Fatal(err)
	}
	return &env{ctx: ctx, store: store, ledger: l, market: m}
}

func (e *env) types() []string {
	evs, _ := e.store.ReadFrom(e.ctx, 1, 0)
	var out []string
	for _, ev := range evs {
		if ev.Type != "Transfer" {
			out = append(out, ev.Type)
		}
	}
	return out
}

func (e *env) bal(id string) int64 { return e.ledger.Balance(ledger.AgentAccount(id)) }

func request() Request {
	return Request{
		Attempt: judge.Attempt{ID: "att1", TicketID: "T1", AgentID: "author"},
		Author:  Candidate{ID: "author", Family: "anthropic", Lineage: "g1", Alive: true},
		Candidates: []Candidate{{ID: "author", Family: "anthropic", Alive: true},
			{ID: "rev", Family: "openai", Lineage: "g2", Alive: true}},
		Ticket: runtime.TicketView{ID: "T1", Title: "t"}, Bounty: 8000, Diff: "+x",
	}
}

func TestVerifiedClaimPaysReviewerAndRejectedClaimCostsFee(t *testing.T) {
	e := newEnv(t)
	v := &titleVerifier{}
	answer := `{"verdict": "request_changes", "comments": [{"path": "calc.py", "line": 3, "text": "negatives"}],
		"bug_claims": [{"title": "real bug", "explanation": "e", "repro_test": "x"},
		               {"title": "bogus", "explanation": "e", "repro_test": "y"}]}`
	r := NewReviewer(fakeSession{answer}, v, e.market, events.NewWriter(e.store, events.Meta{SeasonID: "r", Generation: 1}), rand.New(rand.NewSource(1)))
	out, err := r.Review(e.ctx, request())
	if err != nil {
		t.Fatal(err)
	}
	if out.ReviewerID != "rev" || out.Verified == nil || out.Verified.ID != "att1-c1" || v.calls != 2 || len(out.Comments) != 1 {
		t.Fatalf("outcome = %+v", out)
	}
	want := "ReviewAssigned,ReviewSubmitted,BugClaimSubmitted,BugClaimSubmitted,BugClaimVerified,BugClaimRejected,AttemptFailed"
	if got := strings.Join(e.types(), ","); !strings.HasSuffix(got, want) {
		t.Fatalf("events = %s", got)
	}
	// rev: review fee 800 + author's deposit 1200 + bug bonus 1500 - claim fee 300.
	if e.bal("rev") != 20000+800+1200+1500-300 || e.bal("author") != 20000-1200 {
		t.Errorf("rev = %d, author = %d", e.bal("rev"), e.bal("author"))
	}
}

func TestNoReviewerOrNoReviewMeansApproveWithoutFee(t *testing.T) {
	e := newEnv(t)
	rec := events.NewWriter(e.store, events.Meta{SeasonID: "r", Generation: 1})
	req := request()
	req.Candidates = req.Candidates[:1]
	out, err := NewReviewer(fakeSession{}, &titleVerifier{}, e.market, rec, rand.New(rand.NewSource(1))).Review(e.ctx, req)
	if err != nil || !out.Skipped || out.Verdict != "approve" {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	out, err = NewReviewer(fakeSession{`not json`}, &titleVerifier{}, e.market, rec, rand.New(rand.NewSource(1))).Review(e.ctx, request())
	if err != nil || out.Skipped || out.Verdict != "approve" {
		t.Fatalf("outcome = %+v %v", out, err)
	}
	if e.bal("rev") != 20000 {
		t.Errorf("a malformed review was paid: %d", e.bal("rev"))
	}
	if n := strings.Count(strings.Join(e.types(), ","), "ReviewSubmitted"); n != 2 {
		t.Errorf("ReviewSubmitted events = %d", n)
	}
}

func TestCommentsFeedback(t *testing.T) {
	got := CommentsFeedback([]Comment{{Path: "a.py", Line: 3, Text: "x"}, {Path: "b.py", Text: "y"}})
	if got != "- a.py:3: x\n- b.py: y\n" {
		t.Fatalf("got %q", got)
	}
}
