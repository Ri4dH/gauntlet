// Package workspace runs Workspace mode (docs/workspace.md): the Arena
// engine pointed at the user's own repository. The user's requests become
// tickets through the ticket writer; agents bid, build and review as in
// Arena; the user's test suite is the gate and the user's decision merges.
// Gauntlet works in a clone of the repository; the only thing it writes
// back is a new branch gauntlet/<ticket> per accepted ticket.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/gitx"
	"gauntlet/internal/judge"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
	"gauntlet/internal/market"
	"gauntlet/internal/meter"
	"gauntlet/internal/review"
	"gauntlet/internal/runtime"
	"gauntlet/internal/runtime/builtin"
	"gauntlet/internal/sandbox"
	"gauntlet/internal/season"
	"gauntlet/internal/subcontract"
	"gauntlet/internal/work"
)

// Options configure a workspace.
type Options struct {
	Global     config.Global
	ConfigFile string // workspace.yaml
	DataDir    string // workspaces live under <DataDir>/workspaces
	Docker     *sandbox.Docker
	Git        *gitx.Git
	// LLM serves every model; nil builds a router from Global with the fake
	// provider (no fixture) for fake-* models.
	LLM llm.Client
	Log io.Writer
}

// Runner is one workspace.
type Runner struct {
	o     Options
	w     config.Workspace
	id    string
	dir   string
	seed  int64
	rngs  map[string]*rand.Rand
	clone *gitx.Repo

	store   *events.SQLiteStore
	obs     *events.Observed
	writer  *events.Writer
	rec     *events.Router
	ledger  *ledger.Ledger
	meter   *meter.Meter
	market  *market.Market
	stats   *market.Stats
	fitness *market.Fitness
	roster  *work.Roster
	judge   *judge.Judge
	review  *review.Reviewer
	subs    *subcontract.Manager
	runtime runtime.Runtime
	llm     llm.Client
	breeder *evolution.Breeder
	namer   *evolution.Namer
	image   string
	limits  sandbox.Limits
	closers []func()

	// Loop state, owned by the loop goroutine (see loop.go).
	gen       int
	round     int
	g         *work.Generation
	genStart  int64
	popStart  []work.Agent
	nextAgent int
	roots     map[string]string
	pushed    map[string]string // ticket -> pushed branch

	mu       sync.Mutex // guards the fields below, shared with API calls
	cmds     []command
	wake     chan struct{}
	requests map[string]*request
	tickets  map[string]*ticketInfo
	nextReq  int
	nextTkt  int
	awaiting map[string]bool // attempts waiting for the user
	disputed map[string]bool // claims waiting for the user
	banner   string          // a problem the user should see (rebase conflict, budget)
}

// agentTestCommand is the test command agents are told to run: the
// workspace's, writing its report to /tmp instead of the judge's /out.
func agentTestCommand(w config.Workspace) string {
	return strings.ReplaceAll(w.TestCommand, "/out/", "/tmp/")
}

// gateCommand runs the user's suite on a writable copy of the tree (install
// commands and test runners write files), reporting to /out/report.xml.
func gateCommand(w config.Workspace) string {
	cmd := "rm -rf /tmp/ws && mkdir -p /tmp/ws && cp -R /work/. /tmp/ws && cd /tmp/ws && "
	if w.InstallCommand != nil {
		cmd += "(" + *w.InstallCommand + ") && "
	}
	return cmd + w.TestCommand
}

var idUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

// New loads workspace.yaml, clones the repository and builds every
// component. Close it when done.
func New(ctx context.Context, o Options) (*Runner, error) {
	w, err := config.LoadWorkspace(o.ConfigFile)
	if err != nil {
		return nil, err
	}
	if err := config.ValidateWorkspace(o.Global, w); err != nil {
		return nil, err
	}
	if o.Docker == nil || o.Git == nil {
		return nil, errors.New("workspace needs Docker and git")
	}
	r := &Runner{o: o, w: w, seed: w.Seed, rngs: map[string]*rand.Rand{}, roots: map[string]string{}, pushed: map[string]string{},
		wake: make(chan struct{}, 1), requests: map[string]*request{}, tickets: map[string]*ticketInfo{},
		awaiting: map[string]bool{}, disputed: map[string]bool{}}
	if err := r.setup(ctx); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

func (r *Runner) logf(format string, args ...any) {
	if r.o.Log != nil {
		fmt.Fprintf(r.o.Log, format+"\n", args...)
	}
}

func (r *Runner) rng(name string) *rand.Rand {
	if g, ok := r.rngs[name]; ok {
		return g
	}
	var h int64
	for _, c := range name {
		h = h*31 + int64(c)
	}
	g := rand.New(rand.NewSource(r.seed ^ h))
	r.rngs[name] = g
	return g
}

func (r *Runner) setup(ctx context.Context) error {
	name := strings.Trim(idUnsafe.ReplaceAllString(strings.ToLower(filepath.Base(r.w.Repo)), "-"), "-")
	if name == "" {
		name = "repo"
	}
	root := filepath.Join(r.o.DataDir, "workspaces")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	for n := 1; ; n++ {
		r.id = fmt.Sprintf("%s-%03d", name, n)
		r.dir = filepath.Join(root, r.id)
		if err := os.Mkdir(r.dir, 0o755); err == nil {
			break
		} else if !os.IsExist(err) {
			return err
		}
	}
	var err error
	if r.store, err = events.OpenSQLite(filepath.Join(r.dir, "events.db")); err != nil {
		return err
	}
	r.stats, r.fitness = market.NewStats(), market.NewFitness()
	r.obs = events.Observe(r.store, func(e events.Event) {
		if p, err := e.Decode(); err == nil {
			r.stats.Apply(p)
			if t, ok := p.(*events.Transfer); ok && e.Generation == r.gen {
				r.fitness.Apply(*t)
			}
		}
	})
	r.writer = events.NewWriter(r.obs, events.Meta{SeasonID: r.id})
	r.rec = &events.Router{Default: r.writer}
	r.ledger = ledger.New(r.rec)
	prices, err := meter.NewPriceTable(config.MergedPrices(r.o.Global.Prices, r.w.Prices))
	if err != nil {
		return err
	}
	r.meter = meter.New(meter.Config{Prices: prices, SeasonCap: ledger.USDToCredits(r.w.Budget.MaxUSD),
		OverdraftLimit: r.w.Economy.OverdraftLimit}, r.ledger, r.rec)
	r.market = market.New(r.w.Economy, r.ledger, r.rec)
	r.roster = work.NewRoster(r.ledger, r.stats)
	sb := r.o.Global.Sandbox
	r.limits = sandbox.Limits{CPUs: sb.CPUs, Memory: int64(sb.Memory), PidsLimit: sb.PidsLimit}
	if err := r.buildImage(ctx); err != nil {
		return err
	}
	if err := r.buildRepoAndJudge(ctx); err != nil {
		return err
	}
	return r.buildAgents(ctx)
}

func (r *Runner) buildImage(ctx context.Context) error {
	r.image = r.w.Image.Tag
	if r.w.Image.Dockerfile == "" {
		return nil
	}
	dockerfile, err := sandbox.SafeJoin(r.w.Dir, r.w.Image.Dockerfile)
	if err != nil {
		return err
	}
	dir := filepath.Dir(dockerfile)
	hash, err := sandbox.ContextHash(dir)
	if err != nil {
		return err
	}
	r.image = "gauntlet/workspace:" + hash
	r.logf("building image %s (cached after the first run)", r.image)
	return r.o.Docker.BuildImage(ctx, dir, filepath.Base(dockerfile), r.image, nil)
}

// buildRepoAndJudge clones the user's repository and creates the
// integration branch from base_branch in the clone.
func (r *Runner) buildRepoAndJudge(ctx context.Context) error {
	clone, err := r.o.Git.Clone(ctx, r.w.Repo, filepath.Join(r.dir, "repo"))
	if err != nil {
		return fmt.Errorf("clone %s: %w", r.w.Repo, err)
	}
	r.clone = clone
	base, err := clone.Fetch(ctx, r.w.BaseBranch)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", r.w.BaseBranch, err)
	}
	if _, err := clone.Git(ctx, "branch", "--no-track", r.w.IntegrationBranch, base); err != nil {
		return err
	}
	scratch := filepath.Join(r.dir, "judge")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return err
	}
	runner := &judge.ContainerRunner{Engine: r.o.Docker, Image: r.image, Limits: r.limits,
		Timeout: r.o.Global.Sandbox.JudgeTimeout.Std(), ScratchDir: scratch}
	r.judge, err = judge.New(judge.Options{Repo: clone, Runner: runner, Recorder: r.rec, Tickets: ticketLookup{r},
		ScratchDir: scratch, VisibleCommand: gateCommand(r.w), VisibleReport: "report.xml", Suite: true,
		BaseRate: r.w.Economy.BaseRate, Branch: r.w.IntegrationBranch,
		Static: judge.StaticConfig{ProtectedGlobs: r.w.ProtectedGlobs, AllowNewTests: r.w.AllowNewTests,
			MaxFileKB: r.w.Judge.MaxFileKB, MaxDiffLines: r.w.Judge.MaxDiffLines, ForbiddenPatterns: r.w.Judge.ForbiddenPatterns}})
	return err
}

func (r *Runner) buildAgents(ctx context.Context) error {
	r.llm = r.o.LLM
	if r.llm == nil {
		router, err := llm.NewRouter(r.o.Global, llm.NewFake(r.seed, nil), nil)
		if err != nil {
			return err
		}
		r.llm = router
	}
	bt, err := builtin.New(builtin.Options{Clients: builtin.MeteredClients(r.meter, r.llm), ProtectedGlobs: r.w.ProtectedGlobs,
		TestCommandPatterns: r.w.TestCommandPatterns, AgentTestCommand: agentTestCommand(r.w)})
	if err != nil {
		return err
	}
	rt, closers, err := season.WithCLI(ctx, bt, season.CLISetup{Global: r.o.Global, Docker: r.o.Docker, Meter: r.meter,
		Seeds: r.w.Population.Seeds, RunID: r.id, Dir: r.dir, Image: r.image, Limits: r.limits, ProtectedGlobs: r.w.ProtectedGlobs,
		TestCommand: agentTestCommand(r.w), TestPatterns: r.w.TestCommandPatterns, Log: r.logf})
	r.closers = append(r.closers, closers...)
	if err != nil {
		return err
	}
	r.runtime = rt
	progress := func(attemptID, agentID string) runtime.ProgressSink {
		return runtime.NewEventSink(r.rec, attemptID, agentID, 0)
	}
	scratch := filepath.Join(r.dir, "scratch")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return err
	}
	r.review = review.NewReviewer(&review.BuiltinSession{Runtime: rt, Engine: r.o.Docker, Image: r.image, Limits: r.limits,
		Trees: r.judge, Export: r.clone, Budgets: r.meter, Genome: r.roster.Genome, Progress: progress, Scratch: scratch},
		&claimVerifier{r: r}, r.market, r.rec, r.rng("review"))
	r.subs, err = subcontract.New(subcontract.Options{
		Config: subcontract.Config{MaxPerAttempt: r.w.Economy.MaxSubcontractsPerAttempt, Timeout: r.w.Economy.SubcontractTimeout.Std(),
			Runtime: "builtin", BudgetCeiling: ledger.USDToCredits(r.w.Budget.PerRequestMaxUSD)},
		Market: r.market, Ledger: r.ledger, Recorder: r.rec, Repo: r.clone, Pool: r.roster, Bids: r.bidClient, Stats: r.stats,
		Worker: &subcontract.BuiltinWorker{Runtime: rt, Engine: r.o.Docker, Image: r.image, Limits: r.limits, Repo: r.clone,
			Budgets: r.meter, Genome: r.roster.Genome, Progress: progress, Scratch: scratch},
		Acceptor: r.judge, RNG: r.rng("subcontract"),
	})
	if err != nil {
		return err
	}
	ev := r.w.Evolution
	r.breeder = &evolution.Breeder{Cfg: ev, RNG: r.rng("evolution"), Mutator: &evolution.Mutator{
		Client: r.meter.Client(r.llm, meter.Scope{Purpose: "mutator"}), Model: ev.MutatorModel, MaxChars: ev.MaxAddendumChars}}
	r.namer = evolution.NewNamer(r.rng("names"))
	return nil
}

func (r *Runner) bidClient(agentID string) llm.Client {
	return r.meter.Client(r.llm, meter.Scope{Purpose: "bid", AgentID: agentID})
}

// Close stops the CLI endpoints and closes the event store.
func (r *Runner) Close() {
	for i := len(r.closers) - 1; i >= 0; i-- {
		r.closers[i]()
	}
	r.closers = nil
	if r.store != nil {
		r.store.Close()
	}
}

// ID is the workspace's run ID (its events' season_id).
func (r *Runner) ID() string { return r.id }

// Dir is the workspace directory.
func (r *Runner) Dir() string { return r.dir }

// Store is the workspace's event store (for the API).
func (r *Runner) Store() events.Store { return r.obs }

// Repo is the clone Gauntlet works in.
func (r *Runner) Repo() *gitx.Repo { return r.clone }

// ticketLookup gives the judge ticket metadata for fix tickets.
type ticketLookup struct{ r *Runner }

func (l ticketLookup) Ticket(id string) (judge.TicketInfo, bool) {
	l.r.mu.Lock()
	defer l.r.mu.Unlock()
	t, ok := l.r.tickets[id]
	if !ok {
		return judge.TicketInfo{}, false
	}
	return judge.TicketInfo{ID: id, Title: t.title, Difficulty: t.difficulty, Deps: []string{}}, true
}

// CapUSD is the workspace budget cap.
func (r *Runner) CapUSD() float64 { return r.w.Budget.MaxUSD }
