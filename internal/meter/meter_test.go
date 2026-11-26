package meter

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
)

type env struct {
	store  *events.MemStore
	ledger *ledger.Ledger
	meter  *Meter
}

func newEnv(t *testing.T, seasonCap, overdraft int64) *env {
	t.Helper()
	store := events.NewMemStore()
	w := events.NewWriter(store, events.Meta{SeasonID: "s1", Generation: 1, Round: 1})
	l := ledger.New(w)
	prices, err := NewPriceTable(map[string]config.Price{
		"fake-good":  {USDPerMTok: config.TokenPrices{Input: 1, Output: 1}},
		"fake-broke": {USDPerMTok: config.TokenPrices{Input: 1, Output: 1}},
		"m":          {USDPerMTok: config.TokenPrices{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &env{store: store, ledger: l, meter: New(Config{Prices: prices, SeasonCap: seasonCap, OverdraftLimit: overdraft}, l, w)}
}

func (e *env) eventsOf(t *testing.T, typ string) []events.Payload {
	t.Helper()
	evs, _ := e.store.ReadFrom(context.Background(), 1, 0)
	var out []events.Payload
	for _, ev := range evs {
		if ev.Type == typ {
			p, err := ev.Decode()
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, p)
		}
	}
	return out
}

func userReq(model string, maxTokens int) llm.Request {
	return llm.Request{Model: model, MaxTokens: maxTokens,
		Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.Block{llm.TextBlock("hello there, please do the ticket")}}}}
}

func TestPriceTableCost(t *testing.T) {
	e := newEnv(t, 0, 0)
	p := e.meter.Prices()
	// m: input 30000 cpm, output 150000 cpm, cache_read 3000, cache_write 37500.
	got, _ := p.Cost("m", llm.Usage{Input: 1000, Output: 200, CacheRead: 10000, CacheWrite: 100})
	want := ledger.CeilDiv(1000*30000+200*150000+10000*3000+100*37500, 1_000_000)
	if got != want || got != 94 {
		t.Fatalf("cost = %d, want %d", got, want)
	}
	if c, _ := p.Cost("m", llm.Usage{Input: 1}); c != 1 {
		t.Fatalf("minimum cost = %d, want 1", c)
	}
	if c, _ := p.Cost("m", llm.Usage{}); c != 0 {
		t.Fatalf("empty call cost = %d", c)
	}
	if mc, _ := p.MaxCost("m", 1000, 1000); mc != ledger.CeilDiv(1000*37500+1000*150000, 1_000_000) {
		t.Fatalf("max cost uses the wrong input rate: %d", mc)
	}
}

func TestMeteredClientChargesAgent(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 0, 0)
	if err := e.ledger.Mint(ctx, ledger.AgentAccount("a1"), 20000, "g1"); err != nil {
		t.Fatal(err)
	}
	e.meter.SetBudget("att1", 5000)
	c := e.meter.Client(llm.NewFake(1, nil), Scope{Purpose: "attempt", AgentID: "a1", AttemptID: "att1"})

	resp, err := c.Complete(ctx, userReq("fake-good", 1000))
	if err != nil {
		t.Fatal(err)
	}
	cost, _ := e.meter.Prices().Cost("fake-good", resp.Usage)
	tm := e.eventsOf(t, "TokensMetered")
	if len(tm) != 1 {
		t.Fatalf("TokensMetered events = %d", len(tm))
	}
	got := tm[0].(*events.TokensMetered)
	if got.Account != "agent:a1" || got.AttemptID != "att1" || got.Cost != cost || got.Purpose != "attempt" || got.Estimated {
		t.Errorf("TokensMetered = %+v", got)
	}
	tr := e.eventsOf(t, "Transfer")
	last := tr[len(tr)-1].(*events.Transfer)
	if last.Reason != "token_cost" || last.From != "agent:a1" || last.To != "provider" || last.Amount != cost {
		t.Errorf("Transfer = %+v", last)
	}
	if e.ledger.Balance(ledger.AgentAccount("a1")) != 20000-cost || e.meter.BudgetSpent("att1") != cost || e.meter.SeasonSpent() != cost {
		t.Error("balances not updated")
	}
}

type countingClient struct {
	n    int32
	resp llm.Response
}

func (c *countingClient) Complete(context.Context, llm.Request) (llm.Response, error) {
	atomic.AddInt32(&c.n, 1)
	return c.resp, nil
}

func TestBudgetRefusalsAreCheckedInOrderAndNotForwarded(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name      string
		budget    int64
		balance   int64
		cap       int64
		overdraft int64
		scope     string
	}{
		{"attempt", 5, 100000, 0, 0, "attempt"},
		{"agent", 100000, 5, 0, 0, "agent"},
		{"season", 100000, 100000, 5, 0, "season"},
		{"overdraft lets it through", 100000, 5, 0, 1_000_000, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, c.cap, c.overdraft)
			if err := e.ledger.Mint(ctx, ledger.AgentAccount("a1"), c.balance, "g"); err != nil {
				t.Fatal(err)
			}
			e.meter.SetBudget("att1", c.budget)
			inner := &countingClient{resp: llm.Response{Usage: llm.Usage{Input: 10, Output: 10}}}
			client := e.meter.Client(inner, Scope{Purpose: "attempt", AgentID: "a1", AttemptID: "att1"})
			_, err := client.Complete(ctx, userReq("m", 4000))
			if c.scope == "" {
				if err != nil {
					t.Fatalf("unexpected refusal: %v", err)
				}
				return
			}
			var refused *RefusedError
			if !errors.Is(err, ErrBudgetExhausted) || !errors.As(err, &refused) || refused.Scope != c.scope {
				t.Fatalf("err = %v, want %s refusal", err, c.scope)
			}
			if inner.n != 0 {
				t.Fatal("refused call was forwarded")
			}
			br := e.eventsOf(t, "BudgetRefused")
			if len(br) != 1 || br[0].(*events.BudgetRefused).Scope != c.scope {
				t.Fatalf("BudgetRefused = %+v", br)
			}
		})
	}
}

func TestSystemCallsMintAndChargeSystem(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 0, 0)
	c := e.meter.Client(llm.NewFake(1, nil), Scope{Purpose: "mutator"})
	req := userReq("fake-good", 400)
	req.Meta = map[string]string{"untouched": "yes"}
	if _, err := c.Complete(ctx, req); err != nil {
		t.Fatal(err)
	}
	if len(req.Meta) != 1 {
		t.Error("caller's Meta map was modified")
	}
	if e.ledger.Balance(ledger.System) != 0 || e.ledger.Balance(ledger.Provider) == 0 {
		t.Errorf("system=%d provider=%d", e.ledger.Balance(ledger.System), e.ledger.Balance(ledger.Provider))
	}
}

func TestMissingUsageIsChargedWorstCase(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 0, 0)
	e.ledger.Mint(ctx, ledger.AgentAccount("a1"), 100000, "g")
	inner := &countingClient{resp: llm.Response{Content: []llm.Block{llm.TextBlock("x")}}}
	c := e.meter.Client(inner, Scope{Purpose: "bid", AgentID: "a1"})
	if _, err := c.Complete(ctx, userReq("m", 400)); err != nil {
		t.Fatal(err)
	}
	tm := e.eventsOf(t, "TokensMetered")[0].(*events.TokensMetered)
	if !tm.Estimated || tm.OutputTokens != 400 {
		t.Fatalf("TokensMetered = %+v", tm)
	}
}

func TestConcurrentCallsCannotOverspendBudget(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 0, 0)
	e.ledger.Mint(ctx, ledger.AgentAccount("a1"), 1_000_000, "g")
	req := userReq("m", 1000)
	maxCost, _ := e.meter.Prices().MaxCost("m", llm.EstimateInputTokens(withScopeMeta(req, Scope{Purpose: "attempt", AgentID: "a1", AttemptID: "att1"})), 1000)
	e.meter.SetBudget("att1", 3*maxCost)
	inner := &countingClient{resp: llm.Response{Usage: llm.Usage{Input: 1, Output: 1000}}}
	c := e.meter.Client(inner, Scope{Purpose: "attempt", AgentID: "a1", AttemptID: "att1"})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); c.Complete(ctx, req) }() //nolint:errcheck
	}
	wg.Wait()
	if spent := e.meter.BudgetSpent("att1"); spent > 3*maxCost {
		t.Fatalf("spent %d > budget %d", spent, 3*maxCost)
	}
	if inner.n > 3 {
		t.Fatalf("%d calls forwarded, budget allows 3", inner.n)
	}
}

func TestFakeBrokeHitsTheBudget(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, 0, 0)
	e.ledger.Mint(ctx, ledger.AgentAccount("a1"), 20000, "g")
	e.meter.SetBudget("att1", 3000)
	c := e.meter.Client(llm.NewFake(1, nil), Scope{Purpose: "attempt", AgentID: "a1", AttemptID: "att1"})
	req := userReq("fake-broke", 50000)
	var err error
	for i := 0; i < 100 && err == nil; i++ {
		_, err = c.Complete(ctx, req)
	}
	if !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("fake-broke never hit the budget: %v", err)
	}
	if len(e.eventsOf(t, "BudgetRefused")) != 1 {
		t.Fatal("want exactly one BudgetRefused")
	}
}
