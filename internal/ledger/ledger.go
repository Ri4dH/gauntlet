package ledger

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"gauntlet/internal/events"
)

// ErrInsufficientFunds is returned when a transfer would push an account
// below what the rules allow.
var ErrInsufficientFunds = errors.New("insufficient funds")

// Move is one requested transfer.
type Move struct {
	From   Account
	To     Account
	Amount int64
	Reason Reason
	Ref    string
}

func (m Move) event() events.Transfer {
	return events.Transfer{From: string(m.From), To: string(m.To), Amount: m.Amount, Reason: string(m.Reason), Ref: m.Ref}
}

// Balances is the balance projection: a fold of Transfer events. It enforces
// the transfer rules, so replaying a log also re-checks it.
//
// Agent balances may go negative only through clawback and token_cost. The
// overdraft limit on token spending is enforced by the meter before a call is
// forwarded (internal/meter); the ledger must still record the true cost if a
// call ends up costing more than its estimate.
type Balances struct {
	bal map[Account]int64
}

// NewBalances returns empty balances.
func NewBalances() *Balances {
	return &Balances{bal: map[Account]int64{}}
}

// Check validates m against the rules and current balances without applying it.
func (b *Balances) Check(m Move) error {
	if m.Amount <= 0 {
		return fmt.Errorf("transfer amount must be > 0, got %d", m.Amount)
	}
	if !m.Reason.Valid() {
		return fmt.Errorf("unknown transfer reason %q", m.Reason)
	}
	if err := m.From.Validate(); err != nil {
		return err
	}
	if err := m.To.Validate(); err != nil {
		return err
	}
	if m.From == m.To {
		return fmt.Errorf("transfer from %s to itself", m.From)
	}
	if (m.Reason == ReasonMint) != (m.From == Mint) {
		return fmt.Errorf("only mint transfers may come from the mint account (%s from %s)", m.Reason, m.From)
	}
	if (m.Reason == ReasonBurn) != (m.To == Mint) {
		return fmt.Errorf("only burn transfers may go to the mint account (%s to %s)", m.Reason, m.To)
	}
	if m.From == Mint {
		return nil
	}
	after := b.bal[m.From] - m.Amount
	if after > b.bal[m.From] {
		return fmt.Errorf("transfer of %d overflows %s", m.Amount, m.From)
	}
	if after >= 0 {
		return nil
	}
	if m.From.IsAgent() && (m.Reason == ReasonClawback || m.Reason == ReasonTokenCost) {
		return nil
	}
	return fmt.Errorf("%w: %s has %d, %s needs %d", ErrInsufficientFunds, m.From, b.bal[m.From], m.Reason, m.Amount)
}

// Apply checks and applies m.
func (b *Balances) Apply(m Move) error {
	if err := b.Check(m); err != nil {
		return err
	}
	b.bal[m.From] -= m.Amount
	b.bal[m.To] += m.Amount
	return nil
}

// ApplyEvent folds a stored event. Non-Transfer events are ignored.
func (b *Balances) ApplyEvent(e events.Event) error {
	if e.Type != "Transfer" {
		return nil
	}
	p, err := e.Decode()
	if err != nil {
		return err
	}
	t := p.(*events.Transfer)
	if err := b.Apply(Move{From: Account(t.From), To: Account(t.To), Amount: t.Amount, Reason: Reason(t.Reason), Ref: t.Ref}); err != nil {
		return fmt.Errorf("replay seq %d: %w", e.Seq, err)
	}
	return nil
}

// Balance returns the balance of a.
func (b *Balances) Balance(a Account) int64 { return b.bal[a] }

// Total returns the sum of all accounts except mint: the amount of credits in
// circulation. It changes only through mint and burn.
func (b *Balances) Total() int64 {
	var t int64
	for a, v := range b.bal {
		if a != Mint {
			t += v
		}
	}
	return t
}

// Snapshot returns a copy of all non-zero balances.
func (b *Balances) Snapshot() map[Account]int64 {
	out := make(map[Account]int64, len(b.bal))
	for a, v := range b.bal {
		if v != 0 {
			out[a] = v
		}
	}
	return out
}

// Accounts returns all accounts with a non-zero balance, sorted.
func (b *Balances) Accounts() []Account {
	var out []Account
	for a, v := range b.bal {
		if v != 0 {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Ledger is the live ledger: Balances plus a Recorder. Every successful
// transfer is recorded as a Transfer event before it is applied.
type Ledger struct {
	mu  sync.Mutex
	b   *Balances
	rec events.Recorder
}

// New returns an empty ledger that records transfers through rec.
func New(rec events.Recorder) *Ledger {
	return &Ledger{b: NewBalances(), rec: rec}
}

// Replay rebuilds balances from stored events (without recording anything).
func Replay(evs []events.Event) (*Balances, error) {
	b := NewBalances()
	for _, e := range evs {
		if err := b.ApplyEvent(e); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// Transfer checks, records and applies one move. actor is the event actor.
func (l *Ledger) Transfer(ctx context.Context, actor string, m Move) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.transferLocked(ctx, actor, m)
}

func (l *Ledger) transferLocked(ctx context.Context, actor string, m Move) error {
	if err := l.b.Check(m); err != nil {
		return err
	}
	if err := l.rec.Record(ctx, actor, m.event()); err != nil {
		return fmt.Errorf("record transfer: %w", err)
	}
	return l.b.Apply(m)
}

// Mint creates amount new credits in account to.
func (l *Ledger) Mint(ctx context.Context, to Account, amount int64, ref string) error {
	return l.Transfer(ctx, events.ActorSystem, Move{From: Mint, To: to, Amount: amount, Reason: ReasonMint, Ref: ref})
}

// Burn destroys amount credits from account from.
func (l *Ledger) Burn(ctx context.Context, from Account, amount int64, ref string) error {
	return l.Transfer(ctx, events.ActorSystem, Move{From: from, To: Mint, Amount: amount, Reason: ReasonBurn, Ref: ref})
}

// BurnAll burns the whole positive balance of an account and returns the amount.
func (l *Ledger) BurnAll(ctx context.Context, from Account, ref string) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	amt := l.b.Balance(from)
	if amt <= 0 {
		return 0, nil
	}
	return amt, l.transferLocked(ctx, events.ActorSystem, Move{From: from, To: Mint, Amount: amt, Reason: ReasonBurn, Ref: ref})
}

// ResetTo sets an account to target by burning the excess or minting the
// shortfall (used for the generation-end balance reset).
func (l *Ledger) ResetTo(ctx context.Context, a Account, target int64, ref string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	cur := l.b.Balance(a)
	switch {
	case cur > target:
		return l.transferLocked(ctx, events.ActorSystem, Move{From: a, To: Mint, Amount: cur - target, Reason: ReasonBurn, Ref: ref})
	case cur < target:
		return l.transferLocked(ctx, events.ActorSystem, Move{From: Mint, To: a, Amount: target - cur, Reason: ReasonMint, Ref: ref})
	}
	return nil
}

// EnsureFunded mints into a (typically client or system) whatever is needed
// for it to hold at least amount. It returns the amount minted.
func (l *Ledger) EnsureFunded(ctx context.Context, a Account, amount int64, ref string) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	short := amount - l.b.Balance(a)
	if short <= 0 {
		return 0, nil
	}
	return short, l.transferLocked(ctx, events.ActorSystem, Move{From: Mint, To: a, Amount: short, Reason: ReasonMint, Ref: ref})
}

// FundedTransfer mints whatever m.From lacks to cover m (reason mint, ref
// mintRef), then applies m, both under one lock. Concurrent callers paying
// from the same funded account (the system account during parallel
// held-out runs) therefore never see each other's half-done charges, and
// every charge mints exactly its own shortfall.
func (l *Ledger) FundedTransfer(ctx context.Context, actor string, m Move, mintRef string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if short := m.Amount - l.b.Balance(m.From); short > 0 {
		if err := l.transferLocked(ctx, events.ActorSystem, Move{From: Mint, To: m.From, Amount: short, Reason: ReasonMint, Ref: mintRef}); err != nil {
			return err
		}
	}
	return l.transferLocked(ctx, actor, m)
}

// Release moves the entire balance of an escrow account to to, with the
// given reason, and returns the amount moved (0 if the escrow is empty).
func (l *Ledger) Release(ctx context.Context, actor, escrowRef string, to Account, reason Reason, ref string) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	esc := EscrowAccount(escrowRef)
	amt := l.b.Balance(esc)
	if amt <= 0 {
		return 0, nil
	}
	return amt, l.transferLocked(ctx, actor, Move{From: esc, To: to, Amount: amt, Reason: reason, Ref: ref})
}

// Balance returns the current balance of a.
func (l *Ledger) Balance(a Account) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Balance(a)
}

// Total returns credits in circulation (all accounts except mint).
func (l *Ledger) Total() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Total()
}

// Snapshot returns a copy of all non-zero balances.
func (l *Ledger) Snapshot() map[Account]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Snapshot()
}
