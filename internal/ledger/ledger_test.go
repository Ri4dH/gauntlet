package ledger

import (
	"context"
	"errors"
	"math/rand"
	"testing"

	"gauntlet/internal/events"
)

func newTestLedger(t *testing.T) (*Ledger, *events.MemStore) {
	t.Helper()
	store := events.NewMemStore()
	return New(events.NewWriter(store, events.Meta{SeasonID: "s"})), store
}

func TestTransferRules(t *testing.T) {
	ctx := context.Background()
	l, store := newTestLedger(t)
	a := AgentAccount("a1")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(l.Mint(ctx, Client, 1000, "gen1"))
	must(l.Mint(ctx, a, 100, "gen1"))

	cases := []struct {
		name string
		m    Move
		want error // nil = must succeed; errAny = must fail
	}{
		{"mint from non-mint", Move{From: Client, To: a, Amount: 1, Reason: ReasonMint}, errAny},
		{"non-mint from mint", Move{From: Mint, To: a, Amount: 1, Reason: ReasonPayment}, errAny},
		{"burn not to mint", Move{From: a, To: Client, Amount: 1, Reason: ReasonBurn}, errAny},
		{"zero amount", Move{From: Client, To: a, Amount: 0, Reason: ReasonPayment}, errAny},
		{"self transfer", Move{From: a, To: a, Amount: 1, Reason: ReasonRent}, errAny},
		{"bad reason", Move{From: Client, To: a, Amount: 1, Reason: "gift"}, errAny},
		{"bad account", Move{From: Client, To: "agent:../x", Amount: 1, Reason: ReasonPayment}, errAny},
		{"client overdraw", Move{From: Client, To: a, Amount: 5000, Reason: ReasonPayment}, ErrInsufficientFunds},
		{"rent overdraw", Move{From: a, To: RentSink, Amount: 101, Reason: ReasonRent}, ErrInsufficientFunds},
		{"token cost may go negative", Move{From: a, To: Provider, Amount: 140, Reason: ReasonTokenCost}, nil},
		{"payment from negative agent", Move{From: a, To: Client, Amount: 1, Reason: ReasonSubcontractEscrow}, ErrInsufficientFunds},
		{"clawback may go negative", Move{From: a, To: EscrowAccount("fix:b1"), Amount: 1000, Reason: ReasonClawback}, nil},
	}
	for _, c := range cases {
		err := l.Transfer(ctx, events.ActorSystem, c.m)
		switch {
		case c.want == nil && err != nil:
			t.Errorf("%s: unexpected error %v", c.name, err)
		case c.want == errAny && err == nil:
			t.Errorf("%s: expected an error", c.name)
		case c.want != nil && c.want != errAny && !errors.Is(err, c.want):
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	if got := l.Balance(a); got != 100-140-1000 {
		t.Errorf("agent balance = %d", got)
	}

	// Only successful transfers were recorded; replay reproduces balances.
	evs, _ := store.ReadFrom(ctx, 1, 0)
	if len(evs) != 4 {
		t.Fatalf("recorded %d transfers, want 4", len(evs))
	}
	b, err := Replay(evs)
	if err != nil {
		t.Fatal(err)
	}
	if b.Balance(a) != l.Balance(a) || b.Total() != l.Total() {
		t.Error("replay differs from live ledger")
	}
}

var errAny = errors.New("any error")

func TestEscrowLockAndRelease(t *testing.T) {
	ctx := context.Background()
	l, _ := newTestLedger(t)
	a := AgentAccount("a1")
	if err := l.Mint(ctx, a, 1000, "g"); err != nil {
		t.Fatal(err)
	}
	deposit := CeilMul(0.2, 777) // 155.4 -> 156
	if deposit != 156 {
		t.Fatalf("deposit = %d", deposit)
	}
	if err := l.Transfer(ctx, events.AgentActor("a1"), Move{From: a, To: EscrowAccount("att1"), Amount: deposit, Reason: ReasonDepositLock, Ref: "att1"}); err != nil {
		t.Fatal(err)
	}
	got, err := l.Release(ctx, events.ActorSystem, "att1", PenaltyPool, ReasonDepositForfeit, "att1")
	if err != nil || got != 156 {
		t.Fatalf("release = %d, %v", got, err)
	}
	if again, _ := l.Release(ctx, events.ActorSystem, "att1", a, ReasonDepositReturn, "att1"); again != 0 {
		t.Fatal("escrow released twice")
	}
	if burned, _ := l.BurnAll(ctx, PenaltyPool, "gen-end"); burned != 156 {
		t.Fatalf("burned %d", burned)
	}
	if err := l.ResetTo(ctx, a, 20000, "gen2"); err != nil || l.Balance(a) != 20000 {
		t.Fatalf("reset: %d %v", l.Balance(a), err)
	}
}

// TestPropertyTotalChangesOnlyThroughMintAndBurn runs random operation
// sequences and checks the invariant after every step.
func TestPropertyTotalChangesOnlyThroughMintAndBurn(t *testing.T) {
	ctx := context.Background()
	accounts := []Account{Client, Provider, System, PenaltyPool, RentSink,
		AgentAccount("a1"), AgentAccount("a2"), AgentAccount("a3"), EscrowAccount("x1"), EscrowAccount("fix:b1")}
	allReasons := make([]Reason, 0, len(reasons))
	for r := range reasons {
		allReasons = append(allReasons, r)
	}
	// Map iteration order is random: sort for a reproducible sequence per seed.
	sortReasons(allReasons)

	for seed := int64(1); seed <= 200; seed++ {
		rng := rand.New(rand.NewSource(seed))
		l, store := newTestLedger(t)
		var minted, burned int64
		for step := 0; step < 300; step++ {
			from := accounts[rng.Intn(len(accounts))]
			to := accounts[rng.Intn(len(accounts))]
			reason := allReasons[rng.Intn(len(allReasons))]
			switch rng.Intn(4) {
			case 0:
				from, reason = Mint, ReasonMint
			case 1:
				to, reason = Mint, ReasonBurn
			}
			amount := int64(rng.Intn(2000)) - 100 // includes invalid amounts
			before := l.Total()
			err := l.Transfer(ctx, events.ActorSystem, Move{From: from, To: to, Amount: amount, Reason: reason})
			delta := l.Total() - before
			if err != nil {
				if delta != 0 {
					t.Fatalf("seed %d step %d: failed transfer changed total by %d", seed, step, delta)
				}
				continue
			}
			switch reason {
			case ReasonMint:
				minted += amount
			case ReasonBurn:
				burned += amount
			default:
				if delta != 0 {
					t.Fatalf("seed %d step %d: %s changed total by %d", seed, step, reason, delta)
				}
			}
			for _, a := range accounts {
				bal := l.Balance(a)
				if bal < 0 && !a.IsAgent() {
					t.Fatalf("seed %d: non-agent %s negative (%d)", seed, a, bal)
				}
			}
		}
		if l.Total() != minted-burned {
			t.Fatalf("seed %d: total %d != minted %d - burned %d", seed, l.Total(), minted, burned)
		}
		if l.Total()+l.Balance(Mint) != 0 {
			t.Fatalf("seed %d: mint account does not mirror circulation", seed)
		}
		evs, _ := store.ReadFrom(ctx, 1, 0)
		b, err := Replay(evs)
		if err != nil {
			t.Fatalf("seed %d: replay: %v", seed, err)
		}
		for _, a := range accounts {
			if b.Balance(a) != l.Balance(a) {
				t.Fatalf("seed %d: replay balance of %s = %d, live %d", seed, a, b.Balance(a), l.Balance(a))
			}
		}
	}
}

func sortReasons(r []Reason) {
	for i := 1; i < len(r); i++ {
		for j := i; j > 0 && r[j] < r[j-1]; j-- {
			r[j], r[j-1] = r[j-1], r[j]
		}
	}
}

func TestMoneyHelpers(t *testing.T) {
	cases := []struct {
		ratio  float64
		amount int64
		ceil   int64
		floor  int64
	}{
		{0.2, 5, 1, 1}, {0.1, 4000, 400, 400}, {0.25, 3, 1, 0}, {2.0, 1234, 2468, 2468},
		{0.3, 10, 3, 3}, {1.5, 7, 11, 10}, {0.2, 0, 0, 0},
	}
	for _, c := range cases {
		if got := CeilMul(c.ratio, c.amount); got != c.ceil {
			t.Errorf("CeilMul(%g, %d) = %d, want %d", c.ratio, c.amount, got, c.ceil)
		}
		if got := FloorMul(c.ratio, c.amount); got != c.floor {
			t.Errorf("FloorMul(%g, %d) = %d, want %d", c.ratio, c.amount, got, c.floor)
		}
	}
	if USDToCredits(25.00) != 250000 || USDToCredits(0.00015) != 2 {
		t.Error("USDToCredits wrong")
	}
	if CeilDiv(7, 2) != 4 || CeilDiv(6, 2) != 3 || CeilDiv(-7, 2) != -3 {
		t.Error("CeilDiv wrong")
	}
}
