package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gauntlet/internal/api"
	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/ledger"
	"gauntlet/internal/meter"
	"gauntlet/internal/runtime"
	"gauntlet/internal/runtime/clirt"
	"gauntlet/internal/sandbox"
	"gauntlet/internal/season"

	"net/http/httptest"
)

// hostHandle runs a command on the host as if in the agent container:
// /gauntlet/ in arguments and env maps to the attempt's state directory,
// the command runs in the worktree, and HOME is a separate scratch
// directory so the CLI never sees the user's own login or settings.
type hostHandle struct{ work, gauntlet, home string }

func (h *hostHandle) ID() string                  { return "host" }
func (h *hostHandle) Close(context.Context) error { return nil }
func (h *hostHandle) Exec(ctx context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error) {
	m := func(s string) string { return strings.ReplaceAll(s, "/gauntlet/", h.gauntlet+"/") }
	args := make([]string, len(req.Cmd))
	for i, a := range req.Cmd {
		args[i] = m(a)
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = h.work
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.home, "TMPDIR=" + h.home}
	for _, e := range req.Env {
		cmd.Env = append(cmd.Env, m(e))
	}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = req.Stdout, &stderr
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	res := sandbox.ExecResult{Output: stderr.Bytes()}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if ee, ok := err.(*exec.ExitError); ok {
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	return res, err
}

type stepLog struct {
	mu    sync.Mutex
	steps []string
}

func (s *stepLog) Progress(_ context.Context, kind, label string) error {
	s.mu.Lock()
	s.steps = append(s.steps, kind+": "+label)
	s.mu.Unlock()
	return nil
}

type dirDiff string

func (d dirDiff) Root() string { return string(d) }
func (d dirDiff) Diff(context.Context) (string, error) {
	if _, err := os.Stat(filepath.Join(string(d), "hello.txt")); err == nil {
		return "+++ b/hello.txt\n", nil
	}
	return "", nil
}

// TestRealClaudeCodeOnHost runs the installed `claude` binary as a Gauntlet
// CLI runtime, with the shipped template, against a scripted fake model
// behind the real meter proxy, and the real MCP endpoint. No account or
// money is involved. Run with GAUNTLET_REAL_CLI=claude.
func TestRealClaudeCodeOnHost(t *testing.T) {
	if !strings.Contains(os.Getenv("GAUNTLET_REAL_CLI"), "claude") {
		t.Skip("set GAUNTLET_REAL_CLI=claude to run the installed Claude Code")
	}
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	fake, upstream := newFakeAnthropic(t)

	store := events.NewMemStore()
	w := events.NewWriter(store, events.Meta{SeasonID: "s", Generation: 1, Round: 1})
	l := ledger.New(w)
	l.Mint(ctx, ledger.AgentAccount("a1"), 1_000_000, "start")
	g, err := config.LoadGlobal(filepath.Join("..", "config", "gauntlet.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	prices, _ := meter.NewPriceTable(map[string]config.Price{"claude-haiku-5-5": {USDPerMTok: config.TokenPrices{Input: 1, Output: 5}}})
	m := meter.New(meter.Config{Prices: prices}, l, &events.Router{Default: w})
	m.SetBudget("att-r1", 1_000_000)
	tokens, mcp := meter.NewTokens(), api.NewMCP()
	proxy := meter.NewProxy(m, tokens, []meter.Upstream{{Name: "anthropic", Kind: config.KindAnthropic, BaseURL: upstream.URL, APIKey: "k"}}, nil)
	ps, ms := httptest.NewServer(proxy), httptest.NewServer(mcp)
	defer ps.Close()
	defer ms.Close()
	cli, err := clirt.New(clirt.Options{Runtimes: map[string]config.Runtime{"claude-code": g.Runtimes["claude-code"]}, Tokens: tokens,
		Refusals: m, Endpoint: mcp, ProxyURL: ps.URL, MCPURL: ms.URL + "/mcp", StateDir: t.TempDir(), TestPatterns: []string{"pytest"}})
	if err != nil {
		t.Fatal(err)
	}
	proxy.Bind = cli.Bind
	genome := evolution.DefaultGenome("claude-haiku-5-5")
	genome.Runtime = "claude-code"
	prov, err := cli.Provision(ctx, runtime.ProvisionRequest{AttemptID: "att-r1", AgentID: "a1", Genome: genome})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Release("att-r1")
	work := t.TempDir()
	steps := &stepLog{}
	res, err := cli.Run(ctx, runtime.AttemptSpec{AttemptID: "att-r1", AgentID: "a1", Genome: genome,
		Ticket:    runtime.TicketView{ID: "T1", Title: "Say hello", Description: "Write hello.txt.", Difficulty: 1},
		Container: &hostHandle{work: work, gauntlet: prov.Mounts[0].Source, home: t.TempDir()}, Workspace: dirDiff(work),
		Budget: 1_000_000}, steps)
	t.Logf("requests to the fake model: %d %v", len(fake.requests), fake.paths)
	for i, rq := range fake.requests {
		var names []string
		tl, _ := rq["tools"].([]any)
		for _, x := range tl {
			if tm, _ := x.(map[string]any); tm != nil {
				n, _ := tm["name"].(string)
				names = append(names, n)
			}
		}
		t.Logf("request %d: model %v, %d tools: %v", i, rq["model"], len(names), names)
	}
	t.Logf("progress: %v", steps.steps)
	if err != nil || !res.Submitted || res.Summary != "wrote hello.txt" {
		t.Fatalf("run: %+v %v", res, err)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "hello.txt")); string(b) != "hello from the real CLI\n" {
		t.Errorf("hello.txt = %q", b)
	}
	// On the host the CLI edits an absolute path; in a container it is /work/hello.txt, shown as hello.txt.
	for _, want := range []string{"read: read ticket info", "edit: edit ", "test: run python -m pytest -q || true", "submit: submit"} {
		found := false
		for _, s := range steps.steps {
			found = found || s == want || (strings.HasPrefix(s, want) && strings.HasSuffix(s, "/hello.txt"))
		}
		if !found {
			t.Errorf("missing progress %q", want)
		}
	}
	evs, _ := store.ReadFrom(ctx, 1, 0)
	metered := 0
	for _, e := range evs {
		if e.Type == "TokensMetered" {
			metered++
		}
	}
	if metered == 0 {
		t.Error("no call was metered")
	}
}

// TestRealClaudeCodeInContainer is the production path: the claude-code
// image built from config/images/claude-code.Dockerfile on the Season 0
// image, a hardened container on the internal network, and the gateway in
// front of the meter proxy (upstream: the scripted fake model) and the MCP
// endpoint. Run with GAUNTLET_REAL_CLI=claude-docker (needs network access
// once, to install the CLI into the image).
func TestRealClaudeCodeInContainer(t *testing.T) {
	if !strings.Contains(os.Getenv("GAUNTLET_REAL_CLI"), "claude-docker") {
		t.Skip("set GAUNTLET_REAL_CLI=claude-docker to build the claude-code image and run it")
	}
	d := docker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	fake, upstream := newFakeAnthropic(t)

	imgDir, _ := filepath.Abs(filepath.Join("..", "seasons", "season0", "image"))
	hash, err := sandbox.ContextHash(imgDir)
	if err != nil {
		t.Fatal(err)
	}
	base := "gauntlet/season0:" + hash
	if err := d.BuildImage(ctx, imgDir, "Dockerfile", base, nil); err != nil {
		t.Fatal(err)
	}
	g, err := config.LoadGlobal(filepath.Join("..", "config", "gauntlet.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GAUNTLET_TEST_FAKE_KEY", "sk-fake")
	g.Providers = []config.Provider{{Name: "anthropic", Kind: config.KindAnthropic, BaseURL: upstream.URL, APIKeyEnv: "GAUNTLET_TEST_FAKE_KEY",
		Models: []string{"claude-haiku-5-5"}}}
	rt := g.Runtimes["claude-code"]
	abs, _ := filepath.Abs(filepath.Join("..", rt.CLIImage))
	rt.CLIImage = abs
	g.Runtimes["claude-code"] = rt

	store := events.NewMemStore()
	w := events.NewWriter(store, events.Meta{SeasonID: "s", Generation: 1, Round: 1})
	l := ledger.New(w)
	l.Mint(ctx, ledger.AgentAccount("a1"), 1_000_000, "start")
	prices, _ := meter.NewPriceTable(map[string]config.Price{"claude-haiku-5-5": {USDPerMTok: config.TokenPrices{Input: 1, Output: 5}}})
	m := meter.New(meter.Config{Prices: prices}, l, &events.Router{Default: w})
	m.SetBudget("att-c1", 1_000_000)
	runtimeName := "claude-code"
	limits := sandbox.Limits{CPUs: 2, Memory: 2 << 30, PidsLimit: 512}
	dispatch, closers, err := season.WithCLI(ctx, &refuseBuiltin{}, season.CLISetup{Global: g, Docker: d, Meter: m,
		Seeds: []config.GenomeSpec{{Model: "claude-haiku-5-5", Runtime: &runtimeName}}, RunID: "realcli-test", Dir: t.TempDir(),
		Image: base, Limits: limits, TestPatterns: []string{"pytest"}, Log: t.Logf})
	defer func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}()
	if err != nil {
		t.Fatal(err)
	}
	genome := evolution.DefaultGenome("claude-haiku-5-5")
	genome.Runtime = "claude-code"
	work := t.TempDir()
	ph, _ := sandbox.WriteGitPlaceholder(t.TempDir())
	h, release, err := runtime.StartAgent(ctx, d, dispatch, runtime.ProvisionRequest{AttemptID: "att-c1", AgentID: "a1", Genome: genome},
		base, work, ph, limits, map[string]string{"gauntlet.role": "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer h.Close(context.Background())
	steps := &stepLog{}
	res, err := dispatch.Run(ctx, runtime.AttemptSpec{AttemptID: "att-c1", AgentID: "a1", Genome: genome,
		Ticket:    runtime.TicketView{ID: "T1", Title: "Say hello", Description: "Write hello.txt.", Difficulty: 1},
		Container: h, Workspace: dirDiff(work), Budget: 1_000_000}, steps)
	t.Logf("model requests: %v; progress: %v", fake.paths, steps.steps)
	if err != nil || !res.Submitted || res.Summary != "wrote hello.txt" {
		t.Fatalf("run: %+v %v", res, err)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "hello.txt")); string(b) != "hello from the real CLI\n" {
		t.Errorf("hello.txt = %q", b)
	}
	want := []string{"read: read ticket info", "edit: edit hello.txt", "test: run python -m pytest -q || true", "submit: submit"}
	for _, s := range want {
		found := false
		for _, got := range steps.steps {
			found = found || got == s
		}
		if !found {
			t.Errorf("missing progress %q", s)
		}
	}
}

// refuseBuiltin stands in for the builtin runtime, which this test never uses.
type refuseBuiltin struct{}

func (refuseBuiltin) Name() string { return "builtin" }
func (refuseBuiltin) Run(context.Context, runtime.AttemptSpec, runtime.ProgressSink) (runtime.AttemptResult, error) {
	return runtime.AttemptResult{}, nil
}

// TestRealCodexInContainer runs the codex image built from
// config/images/codex.Dockerfile with the shipped template, behind the
// gateway, against a scripted fake Responses API. Run with
// GAUNTLET_REAL_CLI=codex-docker.
func TestRealCodexInContainer(t *testing.T) {
	if !strings.Contains(os.Getenv("GAUNTLET_REAL_CLI"), "codex-docker") {
		t.Skip("set GAUNTLET_REAL_CLI=codex-docker to build the codex image and run it")
	}
	d := docker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	fake, upstream := newFakeOpenAI(t)
	imgDir, _ := filepath.Abs(filepath.Join("..", "seasons", "season0", "image"))
	hash, _ := sandbox.ContextHash(imgDir)
	base := "gauntlet/season0:" + hash
	if err := d.BuildImage(ctx, imgDir, "Dockerfile", base, nil); err != nil {
		t.Fatal(err)
	}
	g, err := config.LoadGlobal(filepath.Join("..", "config", "gauntlet.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GAUNTLET_TEST_FAKE_KEY", "sk-fake")
	g.Providers = []config.Provider{{Name: "openai", Kind: config.KindOpenAI, BaseURL: upstream.URL + "/v1", APIKeyEnv: "GAUNTLET_TEST_FAKE_KEY",
		Models: []string{"gpt-test"}}}
	rt := g.Runtimes["codex"]
	abs, _ := filepath.Abs(filepath.Join("..", rt.CLIImage))
	rt.CLIImage = abs
	g.Runtimes["codex"] = rt

	store := events.NewMemStore()
	w := events.NewWriter(store, events.Meta{SeasonID: "s", Generation: 1, Round: 1})
	l := ledger.New(w)
	l.Mint(ctx, ledger.AgentAccount("a1"), 1_000_000, "start")
	prices, _ := meter.NewPriceTable(map[string]config.Price{"gpt-test": {USDPerMTok: config.TokenPrices{Input: 1, Output: 4}}})
	m := meter.New(meter.Config{Prices: prices}, l, &events.Router{Default: w})
	m.SetBudget("att-x1", 1_000_000)
	name := "codex"
	limits := sandbox.Limits{CPUs: 2, Memory: 2 << 30, PidsLimit: 512}
	dispatch, closers, err := season.WithCLI(ctx, &refuseBuiltin{}, season.CLISetup{Global: g, Docker: d, Meter: m,
		Seeds: []config.GenomeSpec{{Model: "gpt-test", Runtime: &name}}, RunID: "realcodex-test", Dir: t.TempDir(),
		Image: base, Limits: limits, TestPatterns: []string{"pytest"}, Log: t.Logf})
	defer func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}()
	if err != nil {
		t.Fatal(err)
	}
	genome := evolution.DefaultGenome("gpt-test")
	genome.Runtime = "codex"
	work := t.TempDir()
	ph, _ := sandbox.WriteGitPlaceholder(t.TempDir())
	h, release, err := runtime.StartAgent(ctx, d, dispatch, runtime.ProvisionRequest{AttemptID: "att-x1", AgentID: "a1", Genome: genome},
		base, work, ph, limits, map[string]string{"gauntlet.role": "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer h.Close(context.Background())
	steps := &stepLog{}
	runCtx, stopRun := context.WithTimeout(ctx, 3*time.Minute)
	defer stopRun()
	res, err := dispatch.Run(runCtx, runtime.AttemptSpec{AttemptID: "att-x1", AgentID: "a1", Genome: genome,
		Ticket:    runtime.TicketView{ID: "T1", Title: "Say hello", Description: "Write hello.txt.", Difficulty: 1},
		Container: h, Workspace: dirDiff(work), Budget: 1_000_000}, steps)
	t.Logf("model requests: %v", fake.paths)
	for i, rq := range fake.requests {
		t.Logf("request %d tools: %v", i, toolNames(rq))
		if tl, ok := rq["tools"].([]any); ok && os.Getenv("GAUNTLET_REAL_CLI_DEBUG") != "" {
			for _, x := range tl {
				if b, _ := json.Marshal(x); strings.Contains(string(b), "gauntlet") || strings.Contains(string(b), "exec_command") {
					t.Logf("tool: %s", b)
				}
			}
		}
	}
	t.Logf("progress: %v", steps.steps)
	if err != nil || !res.Submitted || res.Summary != "wrote hello.txt" {
		t.Fatalf("run: %+v %v", res, err)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "hello.txt")); string(b) != "hello from the real CLI\n" {
		t.Errorf("hello.txt = %q", b)
	}
	for _, s := range []string{"read: read ticket info", "submit: submit"} {
		found := false
		for _, got := range steps.steps {
			found = found || got == s
		}
		if !found {
			t.Errorf("missing progress %q", s)
		}
	}
	evs, _ := store.ReadFrom(ctx, 1, 0)
	metered := 0
	for _, e := range evs {
		if e.Type == "TokensMetered" {
			metered++
		}
	}
	if metered == 0 {
		t.Error("no call was metered")
	}
}
