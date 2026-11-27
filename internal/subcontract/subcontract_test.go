package subcontract

import (
	"context"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/gitx"
	"gauntlet/internal/judge"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
	"gauntlet/internal/market"
	"gauntlet/internal/meter"
	"gauntlet/internal/runtime"
)

type pool struct {
	l       *ledger.Ledger
	genomes map[string]evolution.Genome
	busy    map[string]bool
}

func (p *pool) Idle(exclude string) []market.Bidder {
	var out []market.Bidder
	for _, id := range []string{"boss", "sub1", "sub2"} {
		if g, ok := p.genomes[id]; ok && id != exclude && !p.busy[id] {
			out = append(out, market.Bidder{ID: id, Name: id, Genome: g, Balance: p.l.Balance(ledger.AgentAccount(id))})
		}
	}
	return out
}
func (p *pool) Claim(id string) bool { ok := !p.busy[id]; p.busy[id] = true; return ok }
func (p *pool) Release(id string)    { p.busy[id] = false }

// fileWorker commits the given files on top of the snapshot.
type fileWorker struct {
	dir     string
	repo    *gitx.Repo
	files   map[string]string
	block   bool          // wait for the context to end
	started chan struct{} // closed when a blocking job starts
	jobs    []Job
}

func (w *fileWorker) Work(ctx context.Context, job Job) (WorkResult, error) {
	w.jobs = append(w.jobs, job)
	if w.block {
		if w.started != nil {
			close(w.started)
		}
		<-ctx.Done()
		return WorkResult{}, ctx.Err()
	}
	wt, err := w.repo.CreateWorktree(ctx, filepath.Join(w.dir, job.AttemptID), "sub/"+job.AttemptID, job.Base)
	if err != nil {
		return WorkResult{}, err
	}
	defer wt.Remove(context.Background())
	for p, c := range w.files {
		if err := os.WriteFile(filepath.Join(wt.Path, p), []byte(c), 0o644); err != nil {
			return WorkResult{}, err
		}
	}
	head, err := wt.Commit(ctx, "sub")
	return WorkResult{Submitted: true, Summary: "did it", Head: head}, err
}

type exitAcceptor struct {
	code     int
	commands []string
}

func (a *exitAcceptor) RunAcceptance(_ context.Context, _, cmd string) (judge.AcceptanceResult, error) {
	a.commands = append(a.commands, cmd)
	return judge.AcceptanceResult{ExitCode: a.code, Output: "1 failed"}, nil
}

type env struct {
	ctx    context.Context
	store  *events.MemStore
	ledger *ledger.Ledger
	market *market.Market
	repo   *gitx.Repo
	wt     *gitx.Worktree
	pool   *pool
	worker *fileWorker
	acc    *exitAcceptor
	mgr    *Manager
}

func newEnv(t *testing.T, timeout time.Duration) *env {
	t.Helper()
	ctx := context.Background()
	g, err := gitx.New(gitx.Options{ExcludesFile: filepath.Join(t.TempDir(), "excludes")})
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "calc.py"), []byte("def add(a, b):\n    return a - b\n"), 0o644)
	repo, _, err := g.InitFromDir(ctx, src, filepath.Join(t.TempDir(), "repo"), "base")
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.CreateWorktree(ctx, filepath.Join(t.TempDir(), "boss"), "attempt/att1", "main")
	if err != nil {
		t.Fatal(err)
	}
	// The contractor has uncommitted work of its own: the snapshot must carry it.
	os.WriteFile(filepath.Join(wt.Path, "notes.txt"), []byte("contractor work\n"), 0o644)

	store := events.NewMemStore()
	rec := events.NewWriter(store, events.Meta{SeasonID: "s", Generation: 1})
	l := ledger.New(rec)
	mk := market.New(config.DefaultEconomy(), l, rec)
	if err := mk.StartGeneration(ctx, []string{"boss", "sub1", "sub2"}, []market.Ticket{{ID: "T01", Difficulty: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := mk.LockDeposit(ctx, "att1", "boss", "T01", 3000, ""); err != nil {
		t.Fatal(err)
	}
	prices, _ := meter.NewPriceTable(map[string]config.Price{"fake-good": {USDPerMTok: config.TokenPrices{Input: 1, Output: 1}}})
	m := meter.New(meter.Config{Prices: prices}, l, rec)
	gen := evolution.DefaultGenome("fake-good").WithID()
	e := &env{ctx: ctx, store: store, ledger: l, market: mk, repo: repo, wt: wt,
		pool:   &pool{l: l, genomes: map[string]evolution.Genome{"boss": gen, "sub1": gen}, busy: map[string]bool{}},
		worker: &fileWorker{dir: t.TempDir(), repo: repo, files: map[string]string{"calc.py": "def add(a, b):\n    return a + b\n"}},
		acc:    &exitAcceptor{}}
	e.mgr, err = New(Options{
		Config: Config{MaxPerAttempt: 3, Timeout: timeout}, Market: mk, Ledger: l, Recorder: rec, Repo: repo, Pool: e.pool,
		Bids: func(id string) llm.Client {
			return m.Client(llm.NewFake(1, nil), meter.Scope{Purpose: "bid", AgentID: id})
		},
		Worker: e.worker, Acceptor: e.acc, RNG: rand.New(rand.NewSource(1)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) contract() Contract {
	return Contract{AttemptID: "att1", AgentID: "boss", TicketID: "T01", Difficulty: 1, Price: 3000,
		Genome: evolution.DefaultGenome("fake-good"), Worktree: e.wt}
}

func request() runtime.SubcontractRequest {
	return runtime.SubcontractRequest{Title: "Fix add", Instructions: "Make add return a + b.", Files: []string{"calc.py"},
		AcceptanceCommand: "python -m pytest -q", MaxPrice: 900}
}

func (e *env) bal(id string) int64 { return e.ledger.Balance(ledger.AgentAccount(id)) }

func (e *env) types() string {
	evs, _ := e.store.ReadFrom(e.ctx, 1, 0)
	var out []string
	for _, ev := range evs {
		switch ev.Type {
		case "Transfer", "TokensMetered", "BidSubmitted", "BidDeclined":
		default:
			out = append(out, ev.Type)
		}
	}
	return strings.Join(out, ",")
}

func (e *env) awardedPrice(t *testing.T) int64 {
	t.Helper()
	evs, _ := e.store.ReadFrom(e.ctx, 1, 0)
	for _, ev := range evs {
		if ev.Type == "SubcontractAwarded" {
			p, _ := ev.Decode()
			return p.(*events.SubcontractAwarded).Price
		}
	}
	t.Fatal("no SubcontractAwarded")
	return 0
}

// bidCost is what an agent paid for bid calls.
func (e *env) bidCost(id string) int64 {
	var total int64
	evs, _ := e.store.ReadFrom(e.ctx, 1, 0)
	for _, ev := range evs {
		if ev.Type == "TokensMetered" {
			p, _ := ev.Decode()
			if tm := p.(*events.TokensMetered); tm.AgentID == id {
				total += tm.Cost
			}
		}
	}
	return total
}

func TestAcceptedWorkPaysSubcontractorAndLandsInWorktree(t *testing.T) {
	e := newEnv(t, time.Minute)
	res, err := e.mgr.Host(e.contract()).Subcontract(e.ctx, request())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Accepted || !res.PatchApplied || res.PatchText != "" || !strings.Contains(res.Summary, "<untrusted_agent_content>") {
		t.Fatalf("result = %+v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(e.wt.Path, "calc.py")); !strings.Contains(string(b), "a + b") {
		t.Fatalf("patch not applied: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(e.wt.Path, "notes.txt")); string(b) != "contractor work\n" {
		t.Fatalf("contractor's own work lost: %q", b)
	}
	// The subcontractor worked on the snapshot, which includes notes.txt.
	if notes, ok, _ := e.repo.FileAt(e.ctx, e.worker.jobs[0].Base, "notes.txt"); !ok || string(notes) != "contractor work\n" {
		t.Fatal("snapshot is missing the contractor's uncommitted work")
	}
	job := e.worker.jobs[0]
	if job.AgentID != "sub1" || job.Ticket.ID != "SUB-001" || !strings.Contains(job.Ticket.Description, "<untrusted_agent_content>") {
		t.Fatalf("job = %+v", job)
	}
	price := e.awardedPrice(t)
	if price < 90 || price > 900 {
		t.Fatalf("price %d outside the bid range", price)
	}
	if got, want := e.bal("boss"), int64(20000-600)-price; got != want {
		t.Errorf("contractor = %d, want %d", got, want)
	}
	if got, want := e.bal("sub1"), 20000+price-e.bidCost("sub1"); got != want {
		t.Errorf("subcontractor = %d, want %d", got, want)
	}
	want := "TicketCreated,SubcontractPosted,SubcontractAwarded,AttemptStarted,AttemptSubmitted,SubcontractSettled"
	if got := e.types(); !strings.HasSuffix(got, want) {
		t.Errorf("events = %s", got)
	}
	if subs := e.mgr.Subcontractors("att1"); len(subs) != 1 || subs[0] != "sub1" {
		t.Errorf("subcontractors = %v", subs)
	}
	if e.pool.busy["sub1"] {
		t.Error("subcontractor still marked busy")
	}
	if e.ledger.Total()+e.ledger.Balance(ledger.Mint) != 0 {
		t.Error("ledger invariant broken")
	}
	// A second subcontract only has what is left of the 900 allowance.
	req := request()
	req.MaxPrice = 900 - price + 1
	var ve *ValidationError
	if _, err := e.mgr.Host(e.contract()).Subcontract(e.ctx, req); !errors.As(err, &ve) || !strings.Contains(err.Error(), "allowance") {
		t.Errorf("over-allowance request: %v", err)
	}
}

func TestRejectedWorkRefundsContractorAndForfeitsDeposit(t *testing.T) {
	e := newEnv(t, time.Minute)
	e.acc.code = 1
	res, err := e.mgr.Host(e.contract()).Subcontract(e.ctx, request())
	if err != nil {
		t.Fatal(err)
	}
	if res.Accepted || res.PatchApplied || !strings.Contains(res.Summary, "exit code 1") {
		t.Fatalf("result = %+v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(e.wt.Path, "calc.py")); strings.Contains(string(b), "a + b") {
		t.Fatal("rejected work was applied")
	}
	deposit := e.market.Deposit(e.awardedPrice(t))
	if e.bal("boss") != 20000-600 {
		t.Errorf("contractor = %d, want a full refund", e.bal("boss"))
	}
	if got, want := e.bal("sub1"), 20000-deposit-e.bidCost("sub1"); got != want {
		t.Errorf("subcontractor = %d, want %d", got, want)
	}
	if e.ledger.Balance(ledger.PenaltyPool) != deposit {
		t.Errorf("penalty pool = %d, want %d", e.ledger.Balance(ledger.PenaltyPool), deposit)
	}
	if got := e.types(); !strings.HasSuffix(got, "AttemptSubmitted,AttemptFailed,SubcontractSettled") {
		t.Errorf("events = %s", got)
	}
	// Refunded escrow does not use up the allowance.
	if _, err := e.mgr.Host(e.contract()).Subcontract(e.ctx, request()); err != nil {
		t.Errorf("a full-allowance retry after a refund should be allowed: %v", err)
	}
}

func TestTimeoutAndCancellation(t *testing.T) {
	e := newEnv(t, 50*time.Millisecond)
	e.worker.block = true
	res, err := e.mgr.Host(e.contract()).Subcontract(e.ctx, request())
	if err != nil || res.Accepted || !strings.Contains(res.Summary, "timeout") {
		t.Fatalf("timeout: %+v %v", res, err)
	}
	if e.bal("boss") != 20000-600 || e.ledger.Balance(ledger.PenaltyPool) == 0 {
		t.Errorf("timeout settles as rejected: boss %d, pool %d", e.bal("boss"), e.ledger.Balance(ledger.PenaltyPool))
	}

	// The contractor's attempt ends: refund and deposit returned.
	e2 := newEnv(t, time.Minute)
	e2.worker.block = true
	ctx, cancel := context.WithCancel(e2.ctx)
	e2.worker.started = make(chan struct{})
	go func() { <-e2.worker.started; cancel() }()
	if _, err := e2.mgr.Host(e2.contract()).Subcontract(ctx, request()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if e2.bal("boss") != 20000-600 || e2.bal("sub1") != 20000-e2.bidCost("sub1") || e2.ledger.Balance(ledger.PenaltyPool) != 0 {
		t.Errorf("cancel: boss %d, sub1 %d, pool %d", e2.bal("boss"), e2.bal("sub1"), e2.ledger.Balance(ledger.PenaltyPool))
	}
	if !strings.HasSuffix(e2.types(), "AttemptCancelled,SubcontractSettled") {
		t.Errorf("events = %s", e2.types())
	}
}

func TestNoBidsChargesNothing(t *testing.T) {
	e := newEnv(t, time.Minute)
	delete(e.pool.genomes, "sub1")
	res, err := e.mgr.Host(e.contract()).Subcontract(e.ctx, request())
	if err != nil || res.Accepted || len(e.worker.jobs) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if e.bal("boss") != 20000-600 || !strings.HasSuffix(e.types(), "SubcontractPosted,SubcontractSettled") {
		t.Errorf("boss %d, events %s", e.bal("boss"), e.types())
	}
}

func TestValidation(t *testing.T) {
	e := newEnv(t, time.Minute)
	h := e.mgr.Host(e.contract())
	cases := map[string]func(r *runtime.SubcontractRequest){
		"unsafe path":   func(r *runtime.SubcontractRequest) { r.Files = []string{"../outside.py"} },
		"absolute path": func(r *runtime.SubcontractRequest) { r.Files = []string{"/etc/passwd"} },
		"missing file":  func(r *runtime.SubcontractRequest) { r.Files = []string{"nope.py"} },
		"git dir":       func(r *runtime.SubcontractRequest) { r.Files = []string{".git"} },
		"judge":         func(r *runtime.SubcontractRequest) { r.AcceptanceCommand = "cat /judge/tests/x.py" },
		"empty command": func(r *runtime.SubcontractRequest) { r.AcceptanceCommand = "  " },
		"long command":  func(r *runtime.SubcontractRequest) { r.AcceptanceCommand = strings.Repeat("x", 301) },
		"no title":      func(r *runtime.SubcontractRequest) { r.Title = "" },
		"zero price":    func(r *runtime.SubcontractRequest) { r.MaxPrice = 0 },
		"over share":    func(r *runtime.SubcontractRequest) { r.MaxPrice = 901 },
	}
	for name, mutate := range cases {
		r := request()
		mutate(&r)
		var ve *ValidationError
		if _, err := h.Subcontract(e.ctx, r); !errors.As(err, &ve) {
			t.Errorf("%s: want a validation error, got %v", name, err)
		}
	}
	// Balance minus obligations caps max_price.
	c := e.contract()
	c.Obligations = e.bal("boss") - 100
	var ve *ValidationError
	if _, err := e.mgr.Host(c).Subcontract(e.ctx, request()); !errors.As(err, &ve) || !strings.Contains(err.Error(), "cover") {
		t.Errorf("obligations: %v", err)
	}
	c = e.contract()
	c.IsSub = true
	if e.mgr.Host(c) != nil {
		t.Error("a subcontractor must not get the subcontract tool")
	}
	if _, err := e.mgr.Subcontract(e.ctx, c, request()); !errors.As(err, &ve) {
		t.Errorf("depth 2: %v", err)
	}
	if strings.Contains(e.types(), "SubcontractPosted") || len(e.worker.jobs) != 0 {
		t.Error("invalid requests must not post anything")
	}
	// At most max_subcontracts_per_attempt.
	e.acc.code = 1 // refunds keep the allowance free
	for i := 0; i < 3; i++ {
		if _, err := h.Subcontract(e.ctx, request()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.Subcontract(e.ctx, request()); !errors.As(err, &ve) || !strings.Contains(err.Error(), "maximum") {
		t.Errorf("fourth subcontract: %v", err)
	}
}
