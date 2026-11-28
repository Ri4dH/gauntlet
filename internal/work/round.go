package work

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"time"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/gitx"
	"gauntlet/internal/judge"
	"gauntlet/internal/ledger"
	"gauntlet/internal/market"
	"gauntlet/internal/meter"
	"gauntlet/internal/review"
	"gauntlet/internal/runtime"
	"gauntlet/internal/sandbox"
	"gauntlet/internal/subcontract"
)

// Config holds the round-loop settings.
type Config struct {
	MaxParallel    int           // sandbox.max_parallel
	AttemptTimeout time.Duration // per agent turn
	AttemptCeiling int64         // budget.attempt_max_usd in credits (0 = none)
	MaxRounds      int           // evolution.max_rounds_per_generation
	GateRetries    int           // economy.gate_retries
	SeasonCap      int64         // budget.max_usd in credits (0 = none)
	// Workspace mode.
	Branch       string // the integration branch in the judge repo (default main)
	UserApproval bool   // require_user_approval: passing attempts wait for the user
	TicketCap    int64  // per_request_max_usd in credits: total attempt budgets per ticket (0 = none)
	WorktreeDir  string // where this generation's worktrees live
	Scratch      string // scratch space (git placeholder)
}

// Env is everything the round loop works with; the season runner builds it.
type Env struct {
	Store    events.Store    // the store buffers are flushed into
	Writer   *events.Writer  // the default recorder; its meta carries the round
	Rec      events.Recorder // the Router every component records through
	Market   *market.Market
	Ledger   *ledger.Ledger
	Meter    *meter.Meter
	Judge    *judge.Judge
	Repo     *gitx.Repo
	Runtime  runtime.Runtime
	Reviewer *review.Reviewer
	Subs     *subcontract.Manager // nil disables subcontracting
	Stats    *market.Stats
	Bids     market.ClientFor
	Engine   sandbox.Engine
	Image    string
	Limits   sandbox.Limits
	Roster   *Roster
	RNG      *rand.Rand // auctions
	// Fitness returns an agent's fitness so far this generation.
	Fitness func(agentID string) int64
	// Pause, if set, is waited on before every round.
	Pause *Pause
	// OnMerged, if set, runs after an attempt merged and was paid
	// (Workspace: push the ticket's branch to the user's repo).
	OnMerged func(ctx context.Context, ticketID, attemptID, commit string) error
	Cfg      Config
}

// End reasons of a generation's round loop.
const (
	EndDone      = "done"       // every ticket merged or unassignable
	EndMaxRounds = "max_rounds" // evolution.max_rounds_per_generation reached
	EndNoAgents  = "no_agents"  // no solvent agents remain
	EndBudgetCap = "budget_cap" // the season budget cap was reached
)

// Generation runs the rounds of one Arena generation.
type Generation struct {
	env         *Env
	gen         int
	board       *Board
	placeholder string
	failures    map[string][]evolution.Failure // agent -> failures, oldest first
	parked      map[string]*parked             // Workspace: attempts awaiting the user
	ticketSpent map[string]int64               // Workspace: attempt spend per ticket
}

// NewGeneration returns the round loop for generation gen over the
// generation's regular tickets.
func NewGeneration(env *Env, gen int, tickets []Ticket) (*Generation, error) {
	ph, err := sandbox.WriteGitPlaceholder(env.Cfg.Scratch)
	if err != nil {
		return nil, err
	}
	if env.Cfg.Branch == "" {
		env.Cfg.Branch = "main"
	}
	return &Generation{env: env, gen: gen, board: NewBoard(tickets), placeholder: ph,
		failures: map[string][]evolution.Failure{}, parked: map[string]*parked{}, ticketSpent: map[string]int64{}}, nil
}

// Board returns the ticket board.
func (g *Generation) Board() *Board { return g.board }

// Failures returns an agent's failures this generation, most recent first.
func (g *Generation) Failures(agentID string) []evolution.Failure {
	f := g.failures[agentID]
	out := make([]evolution.Failure, 0, len(f))
	for i := len(f) - 1; i >= 0; i-- {
		out = append(out, f[i])
	}
	return out
}

func (g *Generation) addFailure(agentID string, f evolution.Failure) {
	g.failures[agentID] = append(g.failures[agentID], f)
}

func (g *Generation) setRound(round int) {
	m := g.env.Writer.Meta()
	m.Generation, m.Round = g.gen, round
	g.env.Writer.SetMeta(m)
}

// Run runs rounds until the generation is done and returns the end reason
// and the number of rounds played.
func (g *Generation) Run(ctx context.Context) (string, int, error) {
	for round := 1; ; round++ {
		if reason := g.done(round); reason != "" {
			return reason, round - 1, nil
		}
		if g.env.Pause != nil {
			if err := g.env.Pause.Wait(ctx); err != nil {
				return "", round, err
			}
		}
		g.setRound(round)
		if err := g.round(ctx, round); err != nil {
			return "", round, err
		}
	}
}

func (g *Generation) done(round int) string {
	switch {
	case g.board.Done():
		return EndDone
	case g.env.Cfg.SeasonCap > 0 && g.env.Meter.SeasonSpent() >= g.env.Cfg.SeasonCap:
		return EndBudgetCap
	case len(g.env.Roster.Alive()) == 0:
		return EndNoAgents
	case round > g.env.Cfg.MaxRounds:
		return EndMaxRounds
	}
	return ""
}

func (g *Generation) round(ctx context.Context, round int) error {
	rec := g.env.Rec
	if err := rec.Record(ctx, events.ActorSystem, events.RoundStarted{Round: round}); err != nil {
		return err
	}
	for _, id := range g.board.OpenReady() {
		if err := rec.Record(ctx, events.ActorSystem, events.TicketOpened{TicketID: id}); err != nil {
			return err
		}
	}
	open, err := g.capTickets(ctx, g.board.Open())
	if err != nil {
		return err
	}
	atts, err := g.auction(ctx, open, round)
	if err != nil {
		return err
	}
	if err := g.parallel(ctx, atts); err != nil {
		return err
	}
	err = g.pipeline(ctx, atts)
	for _, a := range atts {
		g.cleanup(ctx, a)
	}
	if err != nil {
		return err
	}
	if err := g.roundEnd(ctx); err != nil {
		return err
	}
	return rec.Record(ctx, events.ActorSystem, events.RoundEnded{Round: round})
}

// auction collects bids (one goroutine per agent, flushed in agent order),
// resolves the auctions and starts the awarded attempts.
func (g *Generation) auction(ctx context.Context, open []string, round int) ([]*attempt, error) {
	var tickets []market.Ticket
	for _, id := range open {
		t, ok := g.env.Market.Ticket(id)
		if !ok {
			return nil, fmt.Errorf("work: market does not know ticket %s", id)
		}
		tickets = append(tickets, t)
	}
	alive := g.env.Roster.Alive()
	bufs := make([]*events.Buffer, len(alive))
	bids := make([][]market.Bid, len(alive))
	errs := make([]error, len(alive))
	sem := make(chan struct{}, max(1, g.env.Cfg.MaxParallel))
	var wg sync.WaitGroup
	for i, ag := range alive {
		bufs[i] = events.NewBuffer(g.env.Writer.Meta())
		wg.Add(1)
		go func(i int, ag Agent) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			bctx := events.WithRecorder(ctx, bufs[i])
			bids[i], errs[i] = g.env.Market.CollectBids(bctx, g.env.Bids, tickets, []market.Bidder{g.env.Roster.Bidder(ag)}, g.env.Stats)
		}(i, ag)
	}
	wg.Wait()
	var all []market.Bid
	for i := range alive {
		if errs[i] != nil {
			return nil, errs[i]
		}
		if _, err := bufs[i].Flush(ctx, g.env.Store); err != nil {
			return nil, err
		}
		all = append(all, bids[i]...)
	}
	awards, err := g.env.Market.RunAuctions(ctx, open, all, g.env.Stats, g.env.RNG, round)
	if err != nil {
		return nil, err
	}
	for _, id := range open {
		if g.env.Market.Unassignable(id) {
			g.board.MarkUnassignable(id)
		}
	}
	var atts []*attempt
	for _, aw := range awards {
		bt, _ := g.board.Get(aw.Ticket.ID)
		for _, w := range aw.Winners {
			a, err := g.start(ctx, round, len(atts), aw, bt, w)
			if err != nil {
				return nil, err
			}
			atts = append(atts, a)
		}
		g.board.Assign(aw.Ticket.ID)
	}
	return atts, nil
}

// start locks the deposit, sets the budget, records AttemptStarted and
// prepares the worktree of one awarded attempt.
func (g *Generation) start(ctx context.Context, round, order int, aw market.Award, bt BoardTicket, w market.Bid) (*attempt, error) {
	ag, ok := g.env.Roster.Get(w.AgentID)
	if !ok {
		return nil, fmt.Errorf("work: unknown agent %s", w.AgentID)
	}
	id := fmt.Sprintf("g%d-r%d-%s-%s", g.gen, round, aw.Ticket.ID, ag.ID)
	if err := g.env.Market.LockDeposit(ctx, id, ag.ID, aw.Ticket.ID, w.Price, aw.RaceGroup); err != nil {
		return nil, err
	}
	balance := g.env.Ledger.Balance(ledger.AgentAccount(ag.ID))
	budget := g.ticketBudget(aw.Ticket.ID, g.env.Market.AttemptBudget(balance, w.Price, g.env.Cfg.AttemptCeiling))
	g.env.Meter.SetBudget(id, budget)
	a := &attempt{id: id, agentID: ag.ID, ticketID: aw.Ticket.ID, raceGroup: aw.RaceGroup, order: order,
		price: w.Price, budget: budget, genome: ag.Genome, buf: events.NewBuffer(g.env.Writer.Meta()),
		view: runtime.TicketView{ID: bt.ID, Title: bt.Title, Description: bt.Description,
			AcceptanceCriteria: bt.AcceptanceCriteria, Difficulty: bt.Difficulty}}
	if err := g.prepare(ctx, a); err != nil {
		return nil, err
	}
	if err := g.env.Rec.Record(ctx, events.ActorSystem, events.AttemptStarted{AttemptID: id, TicketID: aw.Ticket.ID,
		AgentID: ag.ID, Runtime: runtime.NameOf(a.genome), BudgetCredits: budget, RaceGroup: aw.RaceGroup, BaseCommit: a.wt.Base}); err != nil {
		return nil, err
	}
	return a, nil
}

// parallel runs every attempt's first turn, static checks and gate in
// parallel (bounded by max_parallel). Each attempt records into its own
// buffer; the buffers are flushed in award order at the barrier.
func (g *Generation) parallel(ctx context.Context, atts []*attempt) error {
	if len(atts) == 0 {
		return nil
	}
	turns := NewTurns(len(atts), g.env.Cfg.MaxParallel)
	errs := make([]error, len(atts))
	var wg sync.WaitGroup
	for i, a := range atts {
		a.turn = turns.Participant(a.order)
		g.env.Roster.SetBusy(a.agentID, true)
		wg.Add(1)
		go func(i int, a *attempt) {
			defer wg.Done()
			defer a.turn.Done()
			actx := events.WithRecorder(ctx, a.buf)
			if err := a.turn.Start(actx); err != nil {
				errs[i] = err
				return
			}
			errs[i] = g.work(actx, a)
		}(i, a)
	}
	wg.Wait()
	for _, a := range atts {
		a.turn = nil
		g.env.Roster.SetBusy(a.agentID, false)
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	for _, a := range atts {
		if _, err := a.buf.Flush(ctx, g.env.Store); err != nil {
			return err
		}
	}
	return nil
}

// roundEnd charges rent and runs the bankruptcy check.
func (g *Generation) roundEnd(ctx context.Context) error {
	alive := g.env.Roster.Alive()
	ids := make([]string, len(alive))
	for i, a := range alive {
		ids[i] = a.ID
	}
	if err := g.env.Market.ChargeRent(ctx, ids); err != nil {
		return err
	}
	states := make([]market.AgentState, len(alive))
	for i, a := range alive {
		states[i] = market.AgentState{ID: a.ID, Fitness: g.env.Fitness(a.ID)}
	}
	out, err := g.env.Market.Bankruptcies(ctx, states, g.board.Open())
	if err != nil {
		return err
	}
	for _, id := range out {
		g.env.Roster.Kill(id)
	}
	return nil
}
