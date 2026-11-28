package season

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"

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
	"gauntlet/internal/subcontract"
	"gauntlet/internal/work"
)

// AgentTestCommand is the visible test command agents run inside /work.
const AgentTestCommand = "python -m pytest -q"

// RunOptions configures a season run.
type RunOptions struct {
	Global     config.Global
	SeasonFile string // season.yaml or a variant, e.g. seasons/season0/season0.fake.yaml
	// Seed overrides the season's seed when HasSeed is set.
	Seed    int64
	HasSeed bool
	Control string // none | respawn | static
	DataDir string // runs are created under <DataDir>/runs
	Docker  *sandbox.Docker
	Git     *gitx.Git
	// LLM serves every model; nil builds a router from Global with the fake
	// provider enabled for fake-* models.
	LLM llm.Client
	Log io.Writer
	// Pause is the Arena pause switch (may be nil).
	Pause *work.Pause
	// Started, if set, is called once the run's event store exists, before
	// the first event, so a server can follow the run live.
	Started func(runID, dir string, store events.Store, repo *gitx.Repo)
}

// runner holds the state of one season run.
type runner struct {
	o       RunOptions
	s       config.Season
	set     work.TicketSet
	runID   string
	dir     string
	seed    int64
	control string

	store     *events.SQLiteStore
	obs       *events.Observed
	writer    *events.Writer
	rec       *events.Router
	ledger    *ledger.Ledger
	meter     *meter.Meter
	market    *market.Market
	stats     *market.Stats
	fitness   *market.Fitness
	fitGen    int
	repo      *gitx.Repo
	base      string
	hidden    string // the judge's per-run copy of the hidden tests
	hiddenSrc string
	judge     *judge.Judge
	refs      *judge.ReferenceChain
	image     string
	limits    sandbox.Limits
	runtime   runtime.Runtime
	llm       llm.Client
	roster    *work.Roster
	reviewer  *review.Reviewer
	subs      *subcontract.Manager
	breeder   *evolution.Breeder
	namer     *evolution.Namer
	rngs      map[string]*rand.Rand
	closers   []func() // CLI-runtime endpoints and gateway, closed when the run ends

	seeds     []evolution.Genome // the original seed genomes (respawn control)
	respawnRR int
	nextAgent int
	roots     map[string]string // genome -> lineage root
	genStart  int64             // first event of the current generation
	popStart  []work.Agent      // the population at the current generation's start
}

// rng returns the seeded RNG of one stream. Streams are independent so a
// change in one component does not shift the others.
func (r *runner) rng(name string) *rand.Rand {
	if g, ok := r.rngs[name]; ok {
		return g
	}
	h := sha256.Sum256([]byte(fmt.Sprintf("%d/%s", r.seed, name)))
	var n int64
	for _, b := range h[:8] {
		n = n<<8 | int64(b)
	}
	g := rand.New(rand.NewSource(n))
	r.rngs[name] = g
	return g
}

func (r *runner) logf(format string, args ...any) {
	if r.o.Log != nil {
		fmt.Fprintf(r.o.Log, format+"\n", args...)
	}
}

// configHash is the SHA-256 of the canonical JSON of the season config.
func configHash(s config.Season) string {
	b, _ := json.Marshal(s)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])[:16]
}

// newRunID picks the first free run directory name.
func newRunID(runs, name string, seed int64, arm string) (string, error) {
	if err := os.MkdirAll(runs, 0o755); err != nil {
		return "", err
	}
	for n := 1; n < 10000; n++ {
		id := fmt.Sprintf("%s-s%d-%s-%03d", name, seed, arm, n)
		if err := os.Mkdir(filepath.Join(runs, id), 0o755); err == nil {
			return id, nil
		} else if !os.IsExist(err) {
			return "", err
		}
	}
	return "", fmt.Errorf("too many runs of %s", name)
}

// setup loads the config and builds every component.
func (r *runner) setup(ctx context.Context) error {
	s, err := config.LoadSeason(r.o.SeasonFile)
	if err != nil {
		return err
	}
	if err := config.ValidateSeason(r.o.Global, s); err != nil {
		return err
	}
	r.s = s
	r.seed = s.Seed
	if r.o.HasSeed {
		r.seed = r.o.Seed
	}
	r.rngs = map[string]*rand.Rand{}
	tdir, _ := s.Path(s.TicketsDir)
	hdir, _ := s.Path(s.HeldoutDir)
	if r.set, err = work.LoadTickets(tdir, hdir); err != nil {
		return err
	}
	arm := "evolution"
	if r.control != "none" {
		arm = r.control
	}
	runs := filepath.Join(r.o.DataDir, "runs")
	if r.runID, err = newRunID(runs, s.Name, r.seed, arm); err != nil {
		return err
	}
	r.dir = filepath.Join(runs, r.runID)
	// The report reads the economy and population settings from here.
	if b, err := json.MarshalIndent(s, "", "  "); err == nil {
		if err := os.WriteFile(filepath.Join(r.dir, "season.json"), b, 0o644); err != nil {
			return err
		}
	}

	if r.store, err = events.OpenSQLite(filepath.Join(r.dir, "events.db")); err != nil {
		return err
	}
	r.stats = market.NewStats()
	r.fitness = market.NewFitness()
	r.obs = events.Observe(r.store, r.observe)
	r.writer = events.NewWriter(r.obs, events.Meta{SeasonID: r.runID})
	r.rec = &events.Router{Default: r.writer}
	r.ledger = ledger.New(r.rec)
	prices, err := meter.NewPriceTable(config.MergedPrices(r.o.Global.Prices, s.Prices))
	if err != nil {
		return err
	}
	r.meter = meter.New(meter.Config{Prices: prices, SeasonCap: ledger.USDToCredits(s.Budget.MaxUSD),
		OverdraftLimit: s.Economy.OverdraftLimit}, r.ledger, r.rec)
	r.market = market.New(s.Economy, r.ledger, r.rec)
	r.roster = work.NewRoster(r.ledger, r.stats)
	r.roots = map[string]string{}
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

// observe feeds every stored event to the live projections.
func (r *runner) observe(e events.Event) {
	p, err := e.Decode()
	if err != nil {
		return
	}
	r.stats.Apply(p)
	if t, ok := p.(*events.Transfer); ok && e.Generation == r.fitGen {
		r.fitness.Apply(*t)
	}
}

func (r *runner) buildImage(ctx context.Context) error {
	r.image = r.s.Image.Tag
	if r.s.Image.Dockerfile == "" {
		return nil
	}
	dockerfile, err := r.s.Path(r.s.Image.Dockerfile)
	if err != nil {
		return err
	}
	contextDir := filepath.Dir(dockerfile)
	hash, err := sandbox.ContextHash(contextDir)
	if err != nil {
		return fmt.Errorf("hash image context: %w", err)
	}
	r.image = fmt.Sprintf("gauntlet/%s:%s", r.s.Name, hash)
	r.logf("building image %s (cached after the first run)", r.image)
	return r.o.Docker.BuildImage(ctx, contextDir, filepath.Base(dockerfile), r.image, nil)
}

// ticketLookup resolves tickets for fix-ticket creation.
type ticketLookup struct{ set work.TicketSet }

func (l ticketLookup) Ticket(id string) (judge.TicketInfo, bool) {
	t, ok := l.set.ByID(id)
	return judge.TicketInfo{ID: t.ID, Title: t.Title, Difficulty: t.Difficulty, Deps: t.Deps}, ok
}

func (r *runner) buildRepoAndJudge(ctx context.Context) error {
	project, _ := r.s.Path(r.s.ProjectDir)
	repo, base, err := r.o.Git.InitFromDir(ctx, project, filepath.Join(r.dir, "repo"), "base")
	if err != nil {
		return fmt.Errorf("create repository: %w", err)
	}
	r.repo, r.base = repo, base
	r.hiddenSrc, _ = r.s.Path(r.s.HiddenDir)
	r.hidden = filepath.Join(r.dir, "hidden")
	if err := copyDir(r.hiddenSrc, r.hidden); err != nil {
		return err
	}
	ini, _ := r.s.Path(filepath.Join(r.s.JudgeDir, "pytest.ini"))
	install := ""
	if r.s.InstallCommand != nil {
		install = *r.s.InstallCommand
	}
	scratch := filepath.Join(r.dir, "judge")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return err
	}
	runner := &judge.ContainerRunner{Engine: r.o.Docker, Image: r.image, Limits: r.limits, HiddenDir: r.hidden,
		PytestIni: ini, InstallCommand: install, Timeout: r.o.Global.Sandbox.JudgeTimeout.Std(), ScratchDir: scratch}
	refDir, _ := r.s.Path(r.s.ReferenceDir)
	order := make([]string, len(r.set.Tickets))
	for i, t := range r.set.Tickets {
		order[i] = t.ID
	}
	r.refs = judge.NewReferenceChain(repo, base, order, func(id string) (string, error) {
		p, err := sandbox.SafeJoin(refDir, id+".patch")
		if err != nil {
			return "", err
		}
		b, err := os.ReadFile(p)
		return string(b), err
	})
	r.judge, err = judge.New(judge.Options{
		Repo: repo, Runner: runner, Recorder: r.rec, Tickets: ticketLookup{r.set}, HiddenDir: r.hidden,
		ScratchDir: scratch, HiddenFeedback: r.s.Judge.HiddenFeedback, VisibleCommand: r.s.VisibleTestCommand,
		HiddenCommand: r.s.Judge.HiddenTestCommand, BaseRate: r.s.Economy.BaseRate, Reference: r.refs,
		Static: judge.StaticConfig{ProtectedGlobs: r.s.ProtectedGlobs, AllowNewTests: r.s.AllowNewTests,
			MaxFileKB: r.s.Judge.MaxFileKB, MaxDiffLines: r.s.Judge.MaxDiffLines, ForbiddenPatterns: r.s.Judge.ForbiddenPatterns},
	})
	return err
}

func (r *runner) buildAgents(ctx context.Context) error {
	r.llm = r.o.LLM
	if r.llm == nil {
		refDir, _ := r.s.Path(r.s.ReferenceDir)
		fixture := NewFixture(refDir).WithRepo(r.repo).WithClaims(r.hiddenSrc)
		router, err := llm.NewRouter(r.o.Global, llm.NewFake(r.seed, fixture), nil)
		if err != nil {
			return err
		}
		r.llm = router
	}
	rt, err := builtin.New(builtin.Options{Clients: builtin.MeteredClients(r.meter, r.llm), ProtectedGlobs: r.s.ProtectedGlobs,
		TestCommandPatterns: r.s.TestCommandPatterns, AgentTestCommand: AgentTestCommand})
	if err != nil {
		return err
	}
	if r.runtime, err = r.withCLI(ctx, rt); err != nil {
		return err
	}
	progress := func(attemptID, agentID string) runtime.ProgressSink {
		return runtime.NewEventSink(r.rec, attemptID, agentID, 0)
	}
	scratch := filepath.Join(r.dir, "scratch")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return err
	}
	r.reviewer = review.NewReviewer(&review.BuiltinSession{Runtime: r.runtime, Engine: r.o.Docker, Image: r.image, Limits: r.limits,
		Trees: r.judge, Export: r.repo, Budgets: r.meter, Genome: r.roster.Genome, Progress: progress, Scratch: scratch},
		r.judge, r.market, r.rec, r.rng("review"))
	ceiling := ledger.USDToCredits(r.s.Budget.AttemptMaxUSD)
	r.subs, err = subcontract.New(subcontract.Options{
		Config: subcontract.Config{MaxPerAttempt: r.s.Economy.MaxSubcontractsPerAttempt, Timeout: r.s.Economy.SubcontractTimeout.Std(),
			Runtime: "builtin", BudgetCeiling: ceiling},
		Market: r.market, Ledger: r.ledger, Recorder: r.rec, Repo: r.repo, Pool: r.roster, Bids: r.bidClient, Stats: r.stats,
		Worker: &subcontract.BuiltinWorker{Runtime: r.runtime, Engine: r.o.Docker, Image: r.image, Limits: r.limits, Repo: r.repo,
			Budgets: r.meter, Genome: r.roster.Genome, Progress: progress, Scratch: scratch},
		Acceptor: r.judge, RNG: r.rng("subcontract"),
	})
	if err != nil {
		return err
	}
	ev := r.s.Evolution
	r.breeder = &evolution.Breeder{Cfg: ev, RNG: r.rng("evolution"), Mutator: &evolution.Mutator{
		Client: r.meter.Client(r.llm, meter.Scope{Purpose: "mutator"}), Model: ev.MutatorModel, MaxChars: ev.MaxAddendumChars}}
	r.namer = evolution.NewNamer(r.rng("names"))
	return nil
}

func (r *runner) bidClient(agentID string) llm.Client {
	return r.meter.Client(r.llm, meter.Scope{Purpose: "bid", AgentID: agentID})
}

// env returns the round-loop environment for generation gen.
func (r *runner) env(gen int) (*work.Env, error) {
	gdir := filepath.Join(r.dir, fmt.Sprintf("g%d", gen))
	wt, scratch := filepath.Join(gdir, "worktrees"), filepath.Join(gdir, "scratch")
	for _, d := range []string{wt, scratch} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	sb := r.o.Global.Sandbox
	return &work.Env{Store: r.obs, Writer: r.writer, Rec: r.rec, Market: r.market, Ledger: r.ledger, Meter: r.meter,
		Judge: r.judge, Repo: r.repo, Runtime: r.runtime, Reviewer: r.reviewer, Subs: r.subs, Stats: r.stats,
		Bids: r.bidClient, Engine: r.o.Docker, Image: r.image, Limits: r.limits, Roster: r.roster, RNG: r.rng("auction"),
		Fitness: func(agentID string) int64 { return r.fitness.Of(agentID) },
		Pause:   r.o.Pause,
		Cfg: work.Config{MaxParallel: sb.MaxParallel, AttemptTimeout: sb.AttemptTimeout.Std(),
			AttemptCeiling: ledger.USDToCredits(r.s.Budget.AttemptMaxUSD), MaxRounds: r.s.Evolution.MaxRoundsPerGeneration,
			GateRetries: r.s.Economy.GateRetries, SeasonCap: ledger.USDToCredits(r.s.Budget.MaxUSD), WorktreeDir: wt, Scratch: scratch},
	}, nil
}

// copyDir copies a directory tree of regular files (no symlinks).
func copyDir(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case info.IsDir():
			if info.Name() == "__pycache__" {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0o755)
		case !info.Mode().IsRegular():
			return fmt.Errorf("refusing to copy %s: not a regular file", p)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}

// close ends the run's CLI-runtime endpoints and gateway, then the store.
func (r *runner) close() {
	for i := len(r.closers) - 1; i >= 0; i-- {
		r.closers[i]()
	}
	r.closers = nil
	if r.store != nil {
		r.store.Close()
	}
}
