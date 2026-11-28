package meter

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
)

// ErrBudgetExhausted is wrapped by every refusal. Runtimes surface it as a
// fatal "budget exhausted".
var ErrBudgetExhausted = errors.New("budget exhausted")

// RefusedError describes a refusal.
type RefusedError struct {
	Scope     string // attempt | agent | season
	Needed    int64
	Remaining int64
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("%s budget exhausted: call needs up to %d credits, %d remaining", e.Scope, e.Needed, e.Remaining)
}

// Unwrap lets errors.Is(err, ErrBudgetExhausted) match.
func (e *RefusedError) Unwrap() error { return ErrBudgetExhausted }

// Purposes paid by the agent; all others are paid by the system account.
var agentPaid = map[string]bool{"attempt": true, "bid": true, "review": true}

// Scope identifies who pays for a call and which budget it counts against.
type Scope struct {
	Purpose   string
	AgentID   string
	AttemptID string
	// BudgetKey names a registered per-attempt (or per-review) budget. It
	// defaults to AttemptID.
	BudgetKey string
}

func (s Scope) budgetKey() string {
	if s.BudgetKey != "" {
		return s.BudgetKey
	}
	return s.AttemptID
}

// Payer returns the paying account.
func (s Scope) Payer() ledger.Account {
	if agentPaid[s.Purpose] {
		return ledger.AgentAccount(s.AgentID)
	}
	return ledger.System
}

// Validate checks the scope.
func (s Scope) Validate() error {
	known := false
	for _, p := range events.Purposes {
		known = known || p == s.Purpose
	}
	if !known {
		return fmt.Errorf("meter: unknown purpose %q", s.Purpose)
	}
	if agentPaid[s.Purpose] && s.AgentID == "" {
		return fmt.Errorf("meter: purpose %s requires an agent", s.Purpose)
	}
	return nil
}

// Ledger is what the meter needs from the ledger.
type Ledger interface {
	Balance(a ledger.Account) int64
	Transfer(ctx context.Context, actor string, m ledger.Move) error
	EnsureFunded(ctx context.Context, a ledger.Account, amount int64, ref string) (int64, error)
	FundedTransfer(ctx context.Context, actor string, m ledger.Move, mintRef string) error
}

// Config configures a Meter.
type Config struct {
	Prices *PriceTable
	// SeasonCap is budget.max_usd in credits; 0 means no cap.
	SeasonCap int64
	// OverdraftLimit is economy.overdraft_limit.
	OverdraftLimit int64
}

// Meter is the accounting core shared by the in-process client and the proxy.
type Meter struct {
	prices    *PriceTable
	ledger    Ledger
	rec       events.Recorder
	overdraft int64

	mu             sync.Mutex
	seasonCap      int64
	seasonSpent    int64
	seasonReserved int64
	reserved       map[ledger.Account]int64
	budgets        map[string]*budget
	refused        map[string]int // attempt -> refused calls
}

type budget struct {
	limit, spent, reserved int64
}

// New returns a Meter.
func New(cfg Config, l Ledger, rec events.Recorder) *Meter {
	return &Meter{
		prices: cfg.Prices, ledger: l, rec: rec, overdraft: cfg.OverdraftLimit,
		seasonCap: cfg.SeasonCap, reserved: map[ledger.Account]int64{}, budgets: map[string]*budget{}, refused: map[string]int{},
	}
}

// Refused reports whether a call of the attempt was refused for budget.
// CLI runtimes use it to report AttemptFailed{budget}.
func (m *Meter) Refused(attemptID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.refused[attemptID] > 0
}

// Prices returns the price table.
func (m *Meter) Prices() *PriceTable { return m.prices }

// SetBudget registers (or replaces) a per-attempt or per-review budget.
func (m *Meter) SetBudget(key string, limit int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, ok := m.budgets[key]; ok {
		b.limit = limit
		return
	}
	m.budgets[key] = &budget{limit: limit}
}

// ClearBudget forgets a budget once its attempt ends.
func (m *Meter) ClearBudget(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.budgets, key)
}

// BudgetSpent returns credits charged against a budget so far.
func (m *Meter) BudgetSpent(key string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, ok := m.budgets[key]; ok {
		return b.spent
	}
	return 0
}

// SeasonSpent returns credits charged across the season (agents and system).
func (m *Meter) SeasonSpent() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.seasonSpent
}

// RestoreSeasonSpent sets the season total when resuming from the event log.
func (m *Meter) RestoreSeasonSpent(spent int64) {
	m.mu.Lock()
	m.seasonSpent = spent
	m.mu.Unlock()
}

// SetSeasonCap changes the season cap (for example when the user raises it).
func (m *Meter) SetSeasonCap(cap int64) {
	m.mu.Lock()
	m.seasonCap = cap
	m.mu.Unlock()
}

// Reservation holds credits for one in-flight call.
type Reservation struct {
	scope  Scope
	model  string
	amount int64
	done   bool
}

// Reserve checks the attempt budget, the payer's balance and the season cap,
// in that order, and holds maxCost until Settle or Release. On refusal it
// records BudgetRefused and returns a *RefusedError.
func (m *Meter) Reserve(ctx context.Context, s Scope, model string, maxCost int64) (*Reservation, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if !m.prices.Has(model) {
		return nil, fmt.Errorf("meter: model %q has no price entry", model)
	}
	m.mu.Lock()
	refusal := m.check(s, maxCost)
	if refusal == nil {
		if b := m.budgets[s.budgetKey()]; b != nil {
			b.reserved += maxCost
		}
		m.reserved[s.Payer()] += maxCost
		m.seasonReserved += maxCost
	}
	if refusal != nil && s.AttemptID != "" {
		m.refused[s.AttemptID]++
	}
	m.mu.Unlock()
	if refusal != nil {
		ev := events.BudgetRefused{Scope: refusal.Scope, AgentID: s.AgentID, AttemptID: s.AttemptID,
			Needed: refusal.Needed, Remaining: refusal.Remaining}
		if err := m.rec.Record(ctx, actorFor(s), ev); err != nil {
			return nil, fmt.Errorf("record budget refusal: %w", err)
		}
		return nil, refusal
	}
	return &Reservation{scope: s, model: model, amount: maxCost}, nil
}

// check must be called with m.mu held.
func (m *Meter) check(s Scope, need int64) *RefusedError {
	if key := s.budgetKey(); key != "" {
		b, ok := m.budgets[key]
		if !ok {
			return &RefusedError{Scope: "attempt", Needed: need, Remaining: 0}
		}
		if rem := b.limit - b.spent - b.reserved; need > rem {
			return &RefusedError{Scope: "attempt", Needed: need, Remaining: rem}
		}
	}
	if payer := s.Payer(); payer.IsAgent() {
		avail := m.ledger.Balance(payer) - m.reserved[payer] + m.overdraft
		if need > avail {
			return &RefusedError{Scope: "agent", Needed: need, Remaining: avail}
		}
	}
	if m.seasonCap > 0 {
		if rem := m.seasonCap - m.seasonSpent - m.seasonReserved; need > rem {
			return &RefusedError{Scope: "season", Needed: need, Remaining: rem}
		}
	}
	return nil
}

func (m *Meter) unreserve(r *Reservation) {
	if b := m.budgets[r.scope.budgetKey()]; b != nil {
		b.reserved -= r.amount
	}
	payer := r.scope.Payer()
	m.reserved[payer] -= r.amount
	if m.reserved[payer] == 0 {
		delete(m.reserved, payer)
	}
	m.seasonReserved -= r.amount
}

// Release returns a reservation unused (the call failed without usage).
func (m *Meter) Release(r *Reservation) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r == nil || r.done {
		return
	}
	r.done = true
	m.unreserve(r)
}

// Settle charges the actual usage of a reserved call: it records
// TokensMetered and a token_cost Transfer from the payer to provider.
// estimated marks calls charged at the worst case because usage was missing.
//
// The reservation is held until the charge has landed in the ledger, so a
// concurrent Reserve never sees the balance without either the hold or the
// debit (it may briefly see both, which only errs toward refusing).
func (m *Meter) Settle(ctx context.Context, r *Reservation, u llm.Usage, estimated bool) (int64, error) {
	cost, err := m.prices.Cost(r.model, u)
	if err != nil {
		m.Release(r)
		return 0, err
	}
	m.mu.Lock()
	if r.done {
		m.mu.Unlock()
		return 0, errors.New("meter: reservation already settled")
	}
	r.done = true
	m.mu.Unlock()

	chargeErr := m.charge(ctx, r, u, cost, estimated)

	m.mu.Lock()
	m.unreserve(r)
	if b := m.budgets[r.scope.budgetKey()]; b != nil {
		b.spent += cost
	}
	m.seasonSpent += cost
	m.mu.Unlock()
	return cost, chargeErr
}

func (m *Meter) charge(ctx context.Context, r *Reservation, u llm.Usage, cost int64, estimated bool) error {
	s := r.scope
	payer := s.Payer()
	actor := actorFor(s)
	tm := events.TokensMetered{
		Account: string(payer), AgentID: s.AgentID, AttemptID: s.AttemptID, Purpose: s.Purpose, Model: r.model,
		InputTokens: int64(u.Input), OutputTokens: int64(u.Output), CacheReadTokens: int64(u.CacheRead),
		CacheWriteTokens: int64(u.CacheWrite), Cost: cost, Estimated: estimated,
	}
	if err := m.rec.Record(ctx, actor, tm); err != nil {
		return fmt.Errorf("record tokens: %w", err)
	}
	if cost == 0 {
		return nil
	}
	ref := s.AttemptID
	if ref == "" {
		ref = s.Purpose
	}
	move := ledger.Move{From: payer, To: ledger.Provider, Amount: cost, Reason: ledger.ReasonTokenCost, Ref: ref}
	var err error
	if payer == ledger.System {
		err = m.ledger.FundedTransfer(ctx, actor, move, "system_topup")
	} else {
		err = m.ledger.Transfer(ctx, actor, move)
	}
	if err != nil {
		return fmt.Errorf("charge token cost: %w", err)
	}
	return nil
}

func actorFor(s Scope) string {
	if agentPaid[s.Purpose] && s.AgentID != "" {
		return events.AgentActor(s.AgentID)
	}
	return events.ActorSystem
}
