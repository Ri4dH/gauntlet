package market

import (
	"context"
	"math/rand"
	"testing"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
	"gauntlet/internal/meter"
)

// bidCost is what every scripted bid call costs: 1,100 tokens at $1 per
// million tokens = 11 credits.
const bidCost = 11

// script is a fake agent's bid answers, by ticket.
type script map[string]string

// scriptedClient answers bid prompts from a script; usage is fixed.
type scriptedClient struct{ s script }

func (c scriptedClient) Complete(_ context.Context, req llm.Request) (llm.Response, error) {
	text, ok := c.s[req.Meta[llm.MetaTicketID]]
	if !ok {
		text = `{"bid": false}`
	}
	return llm.Response{Content: []llm.Block{llm.TextBlock(text)}, Usage: llm.Usage{Input: 1000, Output: 100}}, nil
}

// world is a small economy: ledger, meter and market over an in-memory log.
type world struct {
	t       *testing.T
	ctx     context.Context
	store   *events.MemStore
	rec     *events.Writer
	ledger  *ledger.Ledger
	meter   *meter.Meter
	market  *Market
	scripts map[string]script
	models  map[string]string
	rng     *rand.Rand
}

func newWorld(t *testing.T, edit func(*config.Economy)) *world {
	t.Helper()
	cfg := config.DefaultEconomy()
	if edit != nil {
		edit(&cfg)
	}
	store := events.NewMemStore()
	rec := events.NewWriter(store, events.Meta{SeasonID: "sim", Generation: 1, Round: 1})
	l := ledger.New(rec)
	prices, err := meter.NewPriceTable(map[string]config.Price{
		"sim":       {USDPerMTok: config.TokenPrices{Input: 1, Output: 1}},
		"pricey":    {USDPerMTok: config.TokenPrices{Input: 1000, Output: 1000}},
		"fake-good": {USDPerMTok: config.TokenPrices{Input: 1, Output: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &world{t: t, ctx: context.Background(), store: store, rec: rec, ledger: l,
		meter: meter.New(meter.Config{Prices: prices}, l, rec), market: New(cfg, l, rec),
		scripts: map[string]script{}, models: map[string]string{}, rng: rand.New(rand.NewSource(1))}
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) start(agents []string, tickets ...Ticket) {
	w.t.Helper()
	w.must(w.market.StartGeneration(w.ctx, agents, tickets))
}

// clients returns metered bid clients for the scripted agents.
func (w *world) clients(agentID string) llm.Client {
	var inner llm.Client = scriptedClient{w.scripts[agentID]}
	if w.models[agentID] == "fake-good" {
		inner = llm.NewFake(7, nil)
	}
	return w.meter.Client(inner, meter.Scope{Purpose: "bid", AgentID: agentID})
}

func (w *world) bidders(ids ...string) []Bidder {
	stats := w.stats()
	var out []Bidder
	for _, id := range ids {
		model := w.models[id]
		if model == "" {
			model = "sim"
		}
		g := evolution.DefaultGenome(model)
		out = append(out, Bidder{ID: id, Name: id + "-g1", Genome: g, Balance: w.balance(id), Stats: stats.Get(id)})
	}
	return out
}

func (w *world) round(ticketIDs []string, agents ...string) []Award {
	w.t.Helper()
	var tickets []Ticket
	for _, id := range ticketIDs {
		tk, _ := w.market.Ticket(id)
		tickets = append(tickets, tk)
	}
	stats := w.stats()
	bids, err := w.market.CollectBids(w.ctx, w.clients, tickets, w.bidders(agents...), stats)
	w.must(err)
	awards, err := w.market.RunAuctions(w.ctx, ticketIDs, bids, stats, w.rng, 1)
	w.must(err)
	return awards
}

// startAttempt locks the deposit and records AttemptStarted (as the round
// runner will).
func (w *world) startAttempt(attemptID string, b Bid, raceGroup string) {
	w.t.Helper()
	w.must(w.market.LockDeposit(w.ctx, attemptID, b.AgentID, b.TicketID, b.Price, raceGroup))
	w.must(w.rec.Record(w.ctx, events.AgentActor(b.AgentID), events.AttemptStarted{AttemptID: attemptID,
		TicketID: b.TicketID, AgentID: b.AgentID, Runtime: "builtin", BudgetCredits: 1, RaceGroup: raceGroup}))
}

func (w *world) record(p events.Payload) {
	w.t.Helper()
	w.must(w.rec.Record(w.ctx, events.ActorSystem, p))
}

func (w *world) balance(id string) int64 { return w.ledger.Balance(ledger.AgentAccount(id)) }

func (w *world) account(a ledger.Account) int64 { return w.ledger.Balance(a) }

func (w *world) events(typ string) []events.Payload {
	evs, _ := w.store.ReadFrom(w.ctx, 1, 0)
	var out []events.Payload
	for _, e := range evs {
		if e.Type == typ {
			p, _ := e.Decode()
			out = append(out, p)
		}
	}
	return out
}

func (w *world) stats() *Stats {
	evs, _ := w.store.ReadFrom(w.ctx, 1, 0)
	s, err := BuildStats(evs)
	w.must(err)
	return s
}

func (w *world) fitness() *Fitness {
	evs, _ := w.store.ReadFrom(w.ctx, 1, 0)
	f, err := FitnessOf(evs, 1)
	w.must(err)
	return f
}

// checkInvariant asserts that the mint account mirrors all credits in
// circulation.
func (w *world) checkInvariant() {
	w.t.Helper()
	if w.ledger.Total()+w.ledger.Balance(ledger.Mint) != 0 {
		w.t.Fatalf("ledger invariant broken: total %d, mint %d", w.ledger.Total(), w.ledger.Balance(ledger.Mint))
	}
}

func (w *world) expectBalances(want map[string]int64) {
	w.t.Helper()
	for id, v := range want {
		if got := w.balance(id); got != v {
			w.t.Errorf("balance of %s = %d, want %d", id, got, v)
		}
	}
}

func bid(price int64, conf float64) string {
	return `{"bid": true, "price": ` + itoa(price) + `, "confidence": ` + ftoa(conf) + `, "est_tokens": 5000, "rationale": "scripted"}`
}
