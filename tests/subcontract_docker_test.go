package tests

import (
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/judge"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
	"gauntlet/internal/market"
	"gauntlet/internal/meter"
	"gauntlet/internal/runtime"
	"gauntlet/internal/runtime/builtin"
	"gauntlet/internal/subcontract"
)

// patchFixture serves one reference patch for T01.
type patchFixture struct{ patch string }

func (f patchFixture) Patch(ticketID string, sloppy bool) (string, bool) {
	return f.patch, !sloppy && ticketID == "T01"
}

// testPool offers the agents in idle to subcontract mini-auctions.
type testPool struct {
	l       *ledger.Ledger
	genomes map[string]evolution.Genome
	idle    []string
	busy    map[string]bool
}

func (p *testPool) Idle(exclude string) []market.Bidder {
	var out []market.Bidder
	for _, id := range p.idle {
		if id != exclude && !p.busy[id] {
			out = append(out, market.Bidder{ID: id, Name: id, Genome: p.genomes[id], Balance: p.l.Balance(ledger.AgentAccount(id))})
		}
	}
	return out
}
func (p *testPool) Claim(id string) bool { ok := !p.busy[id]; p.busy[id] = true; return ok }
func (p *testPool) Release(id string)    { delete(p.busy, id) }

// TestSubcontractAcceptance is the acceptance test for build step 8: a fake
// contractor subcontracts its ticket, the acceptance command runs in a judge
// container, and escrow settles correctly whether the work passes (fake-good
// subcontractor) or fails (fake-bad subcontractor). Everything runs in real
// containers.
func TestSubcontractAcceptance(t *testing.T) {
	e := newJudgeEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	rec := events.NewWriter(e.store, events.Meta{SeasonID: "judge-it", Generation: 1})
	l := ledger.New(rec)
	one := config.Price{USDPerMTok: config.TokenPrices{Input: 1, Output: 1}}
	prices, _ := meter.NewPriceTable(map[string]config.Price{"fake-contractor": one, "fake-good": one, "fake-bad": one})
	m := meter.New(meter.Config{Prices: prices}, l, rec)
	mk := market.New(config.DefaultEconomy(), l, rec)
	if err := mk.StartGeneration(ctx, []string{"bad", "boss", "good"}, []market.Ticket{{ID: "T01", Difficulty: 1}}); err != nil {
		t.Fatal(err)
	}

	// The reference fix for T01, as the fake contractor's fixture.
	refWT, err := e.repo.CreateWorktree(ctx, filepath.Join(t.TempDir(), "ref"), "reference/T01", "main")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(refWT.Path, "calc.py"), []byte(goodAdd), 0o644)
	refHead, err := refWT.Commit(ctx, "reference T01")
	if err != nil {
		t.Fatal(err)
	}
	patch, err := e.repo.Diff(ctx, refWT.Base, refHead)
	if err != nil {
		t.Fatal(err)
	}
	fake := llm.NewFake(1, patchFixture{patch})

	rt, err := builtin.New(builtin.Options{Clients: builtin.MeteredClients(m, fake),
		ProtectedGlobs: config.DefaultProtectedGlobs, TestCommandPatterns: []string{"pytest"}, AgentTestCommand: "python -m pytest -q"})
	if err != nil {
		t.Fatal(err)
	}
	genomes := map[string]evolution.Genome{
		"boss": evolution.DefaultGenome("fake-contractor").WithID(),
		"good": evolution.DefaultGenome("fake-good").WithID(),
		"bad":  evolution.DefaultGenome("fake-bad").WithID(),
	}
	genome := func(id string) (evolution.Genome, bool) { g, ok := genomes[id]; return g, ok }
	progress := func(attemptID, agentID string) runtime.ProgressSink {
		return runtime.NewEventSink(rec, attemptID, agentID, 0)
	}
	pool := &testPool{l: l, genomes: genomes, busy: map[string]bool{}}
	mgr, err := subcontract.New(subcontract.Options{
		Config: subcontract.Config{MaxPerAttempt: 3, Timeout: 5 * time.Minute, Runtime: rt.Name()},
		Market: mk, Ledger: l, Recorder: rec, Repo: e.repo, Pool: pool,
		Bids: func(id string) llm.Client { return m.Client(fake, meter.Scope{Purpose: "bid", AgentID: id}) },
		Worker: &subcontract.BuiltinWorker{Runtime: rt, Engine: docker(t), Image: toyImage(t), Limits: testLimits,
			Repo: e.repo, Budgets: m, Genome: genome, Progress: progress, Scratch: t.TempDir()},
		Acceptor: e.judge, RNG: rand.New(rand.NewSource(1)),
	})
	if err != nil {
		t.Fatal(err)
	}

	// contract runs one fake-contractor attempt on T01 at price 3000 and
	// returns it as submitted to the judge.
	contract := func(attemptID string) judge.Attempt {
		t.Helper()
		wt, err := e.repo.CreateWorktree(ctx, filepath.Join(t.TempDir(), attemptID), "attempt/"+attemptID, "main")
		if err != nil {
			t.Fatal(err)
		}
		if err := mk.LockDeposit(ctx, attemptID, "boss", "T01", 3000, ""); err != nil {
			t.Fatal(err)
		}
		m.SetBudget(attemptID, 5000)
		c := subcontract.Contract{AttemptID: attemptID, AgentID: "boss", TicketID: "T01", Difficulty: 1, Price: 3000,
			Genome: genomes["boss"], Worktree: wt}
		res, err := rt.Run(ctx, runtime.AttemptSpec{AttemptID: attemptID, AgentID: "boss", Genome: genomes["boss"],
			Ticket:    runtime.TicketView{ID: "T01", Title: "Fix add", Description: "add(a, b) returns a + b.", Difficulty: 1},
			Container: startAgent(t, wt.Path), Workspace: worktreeWS{wt}, Budget: 5000, Price: 3000, Tools: mgr.Host(c),
		}, progress(attemptID, "boss"))
		if err != nil || !res.Submitted {
			t.Fatalf("contractor attempt %s: %+v %v", attemptID, res, err)
		}
		head, err := wt.Commit(ctx, "attempt "+attemptID)
		if err != nil {
			t.Fatal(err)
		}
		return judge.Attempt{ID: attemptID, TicketID: "T01", AgentID: "boss", Title: "T01", Base: wt.Base, Head: head}
	}
	passesGate := func(a judge.Attempt) bool {
		t.Helper()
		if vs, err := e.judge.StaticCheck(ctx, a); err != nil || len(vs) > 0 {
			t.Fatalf("static check: %+v %v", vs, err)
		}
		tree, _, err := e.judge.RebasedTree(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		g, err := e.judge.Gate(ctx, a, tree)
		if err != nil {
			t.Fatal(err)
		}
		return g.Passed
	}
	settled := func() []events.SubcontractSettled {
		var out []events.SubcontractSettled
		evs, _ := e.store.ReadFrom(ctx, 1, 0)
		for _, ev := range evs {
			if ev.Type == "SubcontractSettled" {
				p, _ := ev.Decode()
				out = append(out, *p.(*events.SubcontractSettled))
			}
		}
		return out
	}
	awarded := func() []events.SubcontractAwarded {
		var out []events.SubcontractAwarded
		evs, _ := e.store.ReadFrom(ctx, 1, 0)
		for _, ev := range evs {
			if ev.Type == "SubcontractAwarded" {
				p, _ := ev.Decode()
				out = append(out, *p.(*events.SubcontractAwarded))
			}
		}
		return out
	}
	tokens := func(agentID string) int64 {
		var total int64
		evs, _ := e.store.ReadFrom(ctx, 1, 0)
		for _, ev := range evs {
			if ev.Type == "TokensMetered" {
				p, _ := ev.Decode()
				if tm := p.(*events.TokensMetered); tm.AgentID == agentID {
					total += tm.Cost
				}
			}
		}
		return total
	}

	// 1. A fake-good subcontractor: the acceptance check passes, the work
	// lands in the contractor's worktree and the escrow pays it.
	pool.idle = []string{"good"}
	good := contract("att1")
	if s := settled(); len(s) != 1 || !s[0].Accepted || s[0].Reason != "accepted" {
		t.Fatalf("first subcontract: %+v", s)
	}
	if !passesGate(good) {
		t.Fatal("the contractor's attempt with accepted subcontracted work should pass the gate")
	}
	if subs := mgr.Subcontractors("att1"); len(subs) != 1 || subs[0] != "good" {
		t.Errorf("subcontractors of att1 = %v", subs)
	}
	price1 := awarded()[0].Price
	if got, want := l.Balance(ledger.AgentAccount("good")), 20000+price1-tokens("good"); got != want {
		t.Errorf("good = %d, want %d (price %d, deposit returned)", got, want, price1)
	}

	// 2. A fake-bad subcontractor: the acceptance check fails, the escrow is
	// refunded, its deposit is forfeited, and the contractor does the work.
	pool.idle = []string{"bad"}
	fallback := contract("att2")
	s := settled()
	if len(s) != 2 || s[1].Accepted || s[1].Reason != "acceptance_failed" {
		t.Fatalf("second subcontract: %+v", s)
	}
	if !passesGate(fallback) {
		t.Fatal("the contractor should have applied the patch itself after the rejection")
	}
	deposit2 := mk.Deposit(awarded()[1].Price)
	if got, want := l.Balance(ledger.AgentAccount("bad")), 20000-deposit2-tokens("bad"); got != want {
		t.Errorf("bad = %d, want %d (deposit %d forfeited)", got, want, deposit2)
	}
	if l.Balance(ledger.PenaltyPool) != deposit2 {
		t.Errorf("penalty pool = %d, want %d", l.Balance(ledger.PenaltyPool), deposit2)
	}
	// The contractor paid both deposits (still locked), the accepted price
	// and its tokens; the rejected escrow came back in full.
	if got, want := l.Balance(ledger.AgentAccount("boss")), 20000-2*mk.Deposit(3000)-price1-tokens("boss"); got != want {
		t.Errorf("boss = %d, want %d", got, want)
	}
	for _, ref := range []string{"sub:att1-s1", "sub:att2-s1", "att1-s1", "att2-s1"} {
		if b := l.Balance(ledger.EscrowAccount(ref)); b != 0 {
			t.Errorf("escrow:%s still holds %d", ref, b)
		}
	}
	if l.Total()+l.Balance(ledger.Mint) != 0 {
		t.Error("ledger invariant broken")
	}

	counts := map[string]int{}
	kinds := map[string]int{}
	evs, _ := e.store.ReadFrom(ctx, 1, 0)
	for _, ev := range evs {
		counts[ev.Type]++
		if ev.Type == "AttemptProgress" {
			p, _ := ev.Decode()
			kinds[p.(*events.AttemptProgress).Kind]++
		}
		if ev.Type == "TicketCreated" {
			p, _ := ev.Decode()
			if tc := p.(*events.TicketCreated); tc.Kind != "sub" || !strings.HasPrefix(tc.TicketID, "SUB-") {
				t.Errorf("unexpected ticket %+v", tc)
			}
		}
	}
	if counts["SubcontractPosted"] != 2 || counts["SubcontractAwarded"] != 2 || counts["TicketCreated"] != 2 ||
		counts["AttemptFailed"] != 1 || kinds["subcontract"] != 2 {
		t.Errorf("event counts = %v, progress kinds = %v", counts, kinds)
	}
}
