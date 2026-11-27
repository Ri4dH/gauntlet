package market

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
)

// Ticket is what the market tracks about a ticket.
type Ticket struct {
	ID          string
	Title       string
	Description string
	Difficulty  int
	Bounty      int64
}

// attempt is the market's record of an awarded attempt.
type attempt struct {
	agentID   string
	ticketID  string
	price     int64
	deposit   int64
	raceGroup string
	paid      int64
	settled   bool
}

// Market holds the economy state of one generation. Its methods are safe for
// concurrent use, but settlement order should follow the round barrier so
// event logs stay deterministic.
type Market struct {
	cfg    config.Economy
	ledger *ledger.Ledger
	rec    events.Recorder

	mu          sync.Mutex
	tickets     map[string]*Ticket
	escalations map[string]int
	attempts    map[string]*attempt
	fixEscrow   map[string]string // fix ticket -> bug id whose clawback funds it
	subs        map[string]*subcontract
}

// New returns a Market.
func New(cfg config.Economy, l *ledger.Ledger, rec events.Recorder) *Market {
	m := &Market{cfg: cfg, ledger: l, rec: rec}
	m.reset()
	return m
}

func (m *Market) reset() {
	m.tickets = map[string]*Ticket{}
	m.escalations = map[string]int{}
	m.attempts = map[string]*attempt{}
	m.fixEscrow = map[string]string{}
	m.subs = map[string]*subcontract{}
}

// Config returns the economy parameters.
func (m *Market) Config() config.Economy { return m.cfg }

// DefaultBounty is difficulty × base_rate.
func (m *Market) DefaultBounty(difficulty int) int64 { return int64(difficulty) * m.cfg.BaseRate }

// Deposit is ceil(deposit_ratio × price).
func (m *Market) Deposit(price int64) int64 { return ledger.CeilMul(m.cfg.DepositRatio, price) }

// MinDeposit is the deposit at the lowest allowed price for a bounty:
// ceil(deposit_ratio × min_price_ratio × bounty), the eligibility bar.
func (m *Market) MinDeposit(bounty int64) int64 {
	return ledger.CeilMul(m.cfg.DepositRatio*m.cfg.MinPriceRatio, bounty)
}

// AttemptBudget is min(balance + overdraft_limit, ceil(multiplier × price)),
// further capped by ceiling (credits; 0 = none, e.g. budget.attempt_max_usd).
func (m *Market) AttemptBudget(balance, price, ceiling int64) int64 {
	b := min(balance+m.cfg.OverdraftLimit, ledger.CeilMul(m.cfg.AttemptBudgetMultiplier, price))
	if ceiling > 0 {
		b = min(b, ceiling)
	}
	return max(0, b)
}

// StartGeneration resets per-generation state: every living agent's balance
// is reset to starting_balance and the client is minted the sum of the
// generation's bounties.
func (m *Market) StartGeneration(ctx context.Context, agentIDs []string, tickets []Ticket) error {
	m.mu.Lock()
	m.reset()
	var total int64
	for i := range tickets {
		t := tickets[i]
		if t.Bounty <= 0 {
			t.Bounty = m.DefaultBounty(t.Difficulty)
		}
		m.tickets[t.ID] = &t
		total += t.Bounty
	}
	m.mu.Unlock()
	for _, id := range sortedCopy(agentIDs) {
		if err := m.ledger.ResetTo(ctx, ledger.AgentAccount(id), m.cfg.StartingBalance, "generation_start"); err != nil {
			return err
		}
	}
	if total > 0 {
		return m.ledger.Mint(ctx, ledger.Client, total, "generation_bounties")
	}
	return nil
}

// AddTicket registers a ticket created during the generation (fix and sub
// tickets) and funds its bounty into the client.
func (m *Market) AddTicket(ctx context.Context, t Ticket) error {
	if t.Bounty <= 0 {
		t.Bounty = m.DefaultBounty(t.Difficulty)
	}
	m.mu.Lock()
	m.tickets[t.ID] = &t
	m.mu.Unlock()
	return m.ledger.Mint(ctx, ledger.Client, t.Bounty, "ticket:"+t.ID)
}

// Ticket returns a tracked ticket.
func (m *Market) Ticket(id string) (Ticket, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tickets[id]
	if !ok {
		return Ticket{}, false
	}
	return *t, true
}

// EndGeneration burns the penalty pool and every leftover client, rent and
// escrow balance. Agent balances are reset by the next StartGeneration.
func (m *Market) EndGeneration(ctx context.Context) error {
	snap := m.ledger.Snapshot()
	accounts := make([]string, 0, len(snap))
	for a := range snap {
		accounts = append(accounts, string(a))
	}
	sort.Strings(accounts)
	for _, a := range accounts {
		acc := ledger.Account(a)
		if acc == ledger.PenaltyPool || acc == ledger.Client || acc == ledger.RentSink || acc.IsEscrow() {
			if _, err := m.ledger.BurnAll(ctx, acc, "generation_end"); err != nil {
				return err
			}
		}
	}
	return nil
}

// ErrUnknownAttempt is returned when settling an attempt the market never awarded.
var ErrUnknownAttempt = errors.New("unknown attempt")

func (m *Market) take(attemptID string) (*attempt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.attempts[attemptID]
	if !ok {
		return nil, fmt.Errorf("%w %s", ErrUnknownAttempt, attemptID)
	}
	if a.settled {
		return nil, fmt.Errorf("attempt %s is already settled", attemptID)
	}
	a.settled = true
	return a, nil
}

func (m *Market) transfer(ctx context.Context, actor string, mv ledger.Move) error {
	if mv.Amount <= 0 {
		return nil
	}
	return m.ledger.Transfer(ctx, actor, mv)
}

// pay moves amount from the client to an account, minting any shortfall
// into the client first.
func (m *Market) pay(ctx context.Context, to ledger.Account, amount int64, reason ledger.Reason, ref string) error {
	if amount <= 0 {
		return nil
	}
	if _, err := m.ledger.EnsureFunded(ctx, ledger.Client, amount, "client_topup"); err != nil {
		return err
	}
	return m.ledger.Transfer(ctx, events.ActorSystem, ledger.Move{From: ledger.Client, To: to, Amount: amount, Reason: reason, Ref: ref})
}

func sortedCopy(ids []string) []string {
	out := append([]string(nil), ids...)
	sort.Strings(out)
	return out
}
