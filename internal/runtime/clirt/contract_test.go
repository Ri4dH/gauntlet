package clirt

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
	"gauntlet/internal/sandbox"
)

var (
	stubOnce sync.Once
	stubPath string
	stubErr  error
)

// TestMain removes the compiled stub CLI when the tests end.
func TestMain(m *testing.M) {
	code := m.Run()
	if stubPath != "" {
		os.RemoveAll(filepath.Dir(stubPath))
	}
	os.Exit(code)
}

// buildStub compiles testdata/stubcli once per test binary.
func buildStub(t *testing.T) string {
	t.Helper()
	stubOnce.Do(func() {
		dir, err := os.MkdirTemp("", "stubcli-")
		if err != nil {
			stubErr = err
			return
		}
		stubPath = filepath.Join(dir, "stubcli")
		out, err := exec.Command("go", "build", "-o", stubPath, "./testdata/stubcli").CombinedOutput()
		if err != nil {
			stubErr = err
			t.Logf("%s", out)
		}
	})
	if stubErr != nil {
		t.Fatalf("build stub CLI: %v", stubErr)
	}
	return stubPath
}

// mountedHandle runs commands on the host as if in the agent container:
// /work and /gauntlet in arguments and env map to their host directories.
type mountedHandle struct {
	work, gauntlet string
}

func (h *mountedHandle) ID() string                  { return "test" }
func (h *mountedHandle) Close(context.Context) error { return nil }

func (h *mountedHandle) mapPath(s string) string {
	s = strings.ReplaceAll(s, "/gauntlet/", h.gauntlet+"/")
	return s
}

func (h *mountedHandle) Exec(ctx context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error) {
	args := make([]string, len(req.Cmd))
	for i, a := range req.Cmd {
		args[i] = h.mapPath(a)
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = h.work
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.work}
	for _, e := range req.Env {
		cmd.Env = append(cmd.Env, h.mapPath(e))
	}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = req.Stdout, &stderr
	cmd.WaitDelay = time.Second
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

// dirWorkspace reports a diff when files appear in /work.
type dirWorkspace struct{ root string }

func (w dirWorkspace) Root() string { return w.root }
func (w dirWorkspace) Diff(context.Context) (string, error) {
	entries, err := os.ReadDir(w.root)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, e := range entries {
		b.WriteString("+++ b/" + e.Name() + "\n")
	}
	return b.String(), nil
}

type recordingSink struct {
	mu    sync.Mutex
	steps []Step
}

func (s *recordingSink) Progress(_ context.Context, kind, label string) error {
	s.mu.Lock()
	s.steps = append(s.steps, Step{kind, label})
	s.mu.Unlock()
	return nil
}

func (s *recordingSink) has(kind, labelPart string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.steps {
		if st.Kind == kind && strings.Contains(st.Label, labelPart) {
			return true
		}
	}
	return false
}

type fakeHost struct {
	mu   sync.Mutex
	reqs []runtime.SubcontractRequest
}

func (h *fakeHost) Subcontract(_ context.Context, req runtime.SubcontractRequest) (runtime.SubcontractResult, error) {
	h.mu.Lock()
	h.reqs = append(h.reqs, req)
	h.mu.Unlock()
	return runtime.SubcontractResult{Accepted: true, Summary: "helper did it", PatchApplied: true}, nil
}

// harness is one CLI runtime wired like a season: the meter proxy in front
// of a fake model provider, the MCP endpoint, attempt tokens.
type harness struct {
	t      *testing.T
	store  *events.MemStore
	meter  *meter.Meter
	tokens *meter.Tokens
	mcp    *api.MCP
	proxy  *httptest.Server
	mcpSrv *httptest.Server
	rt     *Runtime
	stub   string
}

func fakeProvider(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/messages":
			io.WriteString(w, `{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":100,"output_tokens":20}}`)
		case "/v1/chat/completions":
			io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// exampleRuntimes loads the runtime templates of config/gauntlet.example.yaml
// and replaces each CLI with the stub (keeping every flag), so the contract
// tests also check the shipped templates.
func exampleRuntimes(t *testing.T, stub, scenario string) map[string]config.Runtime {
	t.Helper()
	g, err := config.LoadGlobal(filepath.Join("..", "..", "..", "config", "gauntlet.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]config.Runtime{}
	for name, rt := range g.Runtimes {
		dialect := map[string]string{"claude-code": "claude", "codex": "codex"}[name]
		rt.Command = append([]string{stub, dialect}, rt.Command[1:]...)
		env := map[string]string{"STUB_SCENARIO": scenario}
		for k, v := range rt.Env {
			env[k] = v
		}
		rt.Env = env
		out[name] = rt
	}
	return out
}

func newHarness(t *testing.T, scenario string, budget int64) *harness {
	t.Helper()
	h := &harness{t: t, store: events.NewMemStore(), stub: buildStub(t)}
	w := events.NewWriter(h.store, events.Meta{SeasonID: "s", Generation: 1, Round: 1})
	l := ledger.New(w)
	l.Mint(context.Background(), ledger.AgentAccount("a1"), 1_000_000, "start")
	prices, err := meter.NewPriceTable(map[string]config.Price{"claude-test": {USDPerMTok: config.TokenPrices{Input: 3, Output: 15}},
		"gpt-test": {USDPerMTok: config.TokenPrices{Input: 1, Output: 4}}})
	if err != nil {
		t.Fatal(err)
	}
	h.meter = meter.New(meter.Config{Prices: prices}, l, &events.Router{Default: w})
	h.meter.SetBudget("att-1", budget)
	h.tokens = meter.NewTokens()
	h.mcp = api.NewMCP()
	up := fakeProvider(t)
	proxy := meter.NewProxy(h.meter, h.tokens, []meter.Upstream{
		{Name: "anthropic", Kind: config.KindAnthropic, BaseURL: up.URL, APIKey: "real-key-a"},
		{Name: "openai", Kind: config.KindOpenAI, BaseURL: up.URL + "/v1", APIKey: "real-key-o"}}, nil)
	h.proxy = httptest.NewServer(proxy)
	h.mcpSrv = httptest.NewServer(h.mcp)
	t.Cleanup(h.proxy.Close)
	t.Cleanup(h.mcpSrv.Close)
	h.rt, err = New(Options{Runtimes: exampleRuntimes(t, h.stub, scenario), Tokens: h.tokens, Refusals: h.meter, Endpoint: h.mcp,
		ProxyURL: h.proxy.URL, MCPURL: h.mcpSrv.URL + "/mcp", StateDir: t.TempDir(), ProtectedGlobs: []string{"tests/**"},
		TestCommand: "pytest -q", TestPatterns: []string{"pytest"}})
	if err != nil {
		t.Fatal(err)
	}
	proxy.Bind = h.rt.Bind
	return h
}

type outcome struct {
	token, dir string
	res        runtime.AttemptResult
	err        error
	sink       *recordingSink
	work       string
	buf        *events.Buffer
}

func (h *harness) run(name string, g evolution.Genome, tools runtime.ToolHost, timeout time.Duration) outcome {
	h.t.Helper()
	g.Runtime = name
	work := h.t.TempDir()
	prov, err := h.rt.Provision(context.Background(), runtime.ProvisionRequest{AttemptID: "att-1", AgentID: "a1", Genome: g})
	if err != nil {
		h.t.Fatal(err)
	}
	if prov.Network != sandbox.InternalNetwork || len(prov.Mounts) != 1 || prov.Mounts[0].Target != "/gauntlet" || !prov.Mounts[0].ReadOnly {
		h.t.Fatalf("provision = %+v", prov)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	buf := events.NewBuffer(events.Meta{SeasonID: "s", Generation: 1, Round: 1})
	ctx = events.WithRecorder(ctx, buf)
	sink := &recordingSink{}
	res, err := h.rt.Run(ctx, runtime.AttemptSpec{AttemptID: "att-1", AgentID: "a1", Genome: g,
		Ticket: runtime.TicketView{ID: "T1", Title: "Add a stub file", Description: "Write stub.txt.", Difficulty: 2,
			AcceptanceCriteria: []string{"stub.txt exists"}},
		Container: &mountedHandle{work: work, gauntlet: prov.Mounts[0].Source}, Workspace: dirWorkspace{work},
		Budget: 5000, Price: 1000, Tools: tools}, sink)
	var cfg struct {
		MCPServers map[string]struct{ Headers map[string]string } `json:"mcpServers"`
	}
	b, _ := os.ReadFile(filepath.Join(prov.Mounts[0].Source, "mcp.json"))
	json.Unmarshal(b, &cfg)
	tok := strings.TrimPrefix(cfg.MCPServers["gauntlet"].Headers["Authorization"], "Bearer ")
	return outcome{token: tok, dir: prov.Mounts[0].Source, res: res, err: err, sink: sink, work: work, buf: buf}
}

func genome(model string, subcontract bool) evolution.Genome {
	g := evolution.DefaultGenome(model)
	g.SubcontractPolicy.Enabled, g.SubcontractPolicy.MaxShare = subcontract, 0.5
	return g
}

var dialects = []struct{ runtime, model string }{{"claude-code", "claude-test"}, {"codex", "gpt-test"}}

// TestCLIContractSubmitThroughMCP is the main contract: the CLI calls its
// model through the meter proxy with the attempt token, reads the ticket and
// submits through the MCP endpoint, and its event stream becomes progress.
func TestCLIContractSubmitThroughMCP(t *testing.T) {
	for _, d := range dialects {
		t.Run(d.runtime, func(t *testing.T) {
			h := newHarness(t, "submit", 1_000_000)
			o := h.run(d.runtime, genome(d.model, false), nil, time.Minute)
			if o.err != nil || !o.res.Submitted {
				t.Fatalf("run: %+v %v", o.res, o.err)
			}
			if !strings.HasPrefix(o.res.Summary, "stub done; tools: ticket_info,submit") {
				t.Errorf("summary %q (subcontract must be hidden when the genome may not subcontract)", o.res.Summary)
			}
			if b, _ := os.ReadFile(filepath.Join(o.work, "stub.txt")); !strings.Contains(string(b), "Ticket T1: Add a stub file") {
				t.Errorf("the CLI did not get the ticket through ticket_info: %q", b)
			}
			for _, want := range []Step{{runtime.KindRead, "ticket info"}, {runtime.KindEdit, "edit stub.txt"},
				{runtime.KindTest, "run pytest -q"}, {runtime.KindSubmit, "submit"}} {
				if !o.sink.has(want.Kind, want.Label) {
					t.Errorf("missing progress %v in %v", want, o.sink.steps)
				}
			}
			// The model call was metered to the agent, inside the attempt's recorder.
			var metered *events.TokensMetered
			for _, e := range bufEvents(t, o.buf) {
				if tm, ok := e.(*events.TokensMetered); ok {
					metered = tm
				}
			}
			if metered == nil || metered.AgentID != "a1" || metered.AttemptID != "att-1" || metered.Purpose != "attempt" ||
				metered.Model != d.model || metered.InputTokens != 100 || metered.Cost <= 0 {
				t.Errorf("metered = %+v", metered)
			}
			// The token never reaches the event log, and stops working on release.
			tok := o.token
			for _, e := range bufEvents(t, o.buf) {
				if b, _ := json.Marshal(e); strings.Contains(string(b), tok) {
					t.Errorf("the attempt token leaked into %T", e)
				}
			}
			if code := post(t, h.proxy.URL+"/anthropic/v1/messages", tok); code == http.StatusUnauthorized {
				t.Errorf("the token should work before release")
			}
			h.rt.Release("att-1")
			if code := post(t, h.proxy.URL+"/anthropic/v1/messages", tok); code != http.StatusUnauthorized {
				t.Errorf("proxy after release: %d", code)
			}
			if code := postMCP(t, h.mcpSrv.URL+"/mcp", tok); code != http.StatusUnauthorized {
				t.Errorf("MCP after release: %d", code)
			}
			if _, err := os.Stat(o.dir); !os.IsNotExist(err) {
				t.Errorf("the /gauntlet directory survived release: %v", err)
			}
		})
	}
}

func postMCP(t *testing.T, url, token string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func post(t *testing.T, url, token string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(`{"model":"claude-test","max_tokens":10}`))
	req.Header.Set("x-api-key", token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func bufEvents(t *testing.T, b *events.Buffer) []events.Payload {
	t.Helper()
	store := events.NewMemStore()
	evs, err := b.Flush(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]events.Payload, 0, len(evs))
	for _, e := range evs {
		p, err := e.Decode()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestCLIContractSubcontract(t *testing.T) {
	for _, d := range dialects {
		t.Run(d.runtime, func(t *testing.T) {
			h := newHarness(t, "subcontract", 1_000_000)
			host := &fakeHost{}
			o := h.run(d.runtime, genome(d.model, true), host, time.Minute)
			if o.err != nil || !o.res.Submitted || !strings.Contains(o.res.Summary, "ticket_info,submit,subcontract") {
				t.Fatalf("run: %+v %v", o.res, o.err)
			}
			if len(host.reqs) != 1 || host.reqs[0].Title != "helper" || host.reqs[0].MaxPrice != 10 {
				t.Errorf("subcontract requests = %+v", host.reqs)
			}
			if b, _ := os.ReadFile(filepath.Join(o.work, "sub.txt")); !strings.Contains(string(b), `"accepted":true`) {
				t.Errorf("subcontract result returned to the CLI: %q", b)
			}
			if !o.sink.has(runtime.KindSubcontract, "subcontract helper") {
				t.Errorf("no subcontract progress: %v", o.sink.steps)
			}
		})
	}
}

// TestCLIContractOutcomes: submission by exit code with a diff, and every
// failure reason a CLI attempt can end with.
func TestCLIContractOutcomes(t *testing.T) {
	cases := []struct {
		scenario  string
		budget    int64
		timeout   time.Duration
		submitted bool
		reason    string
	}{
		{"exit-diff", 1_000_000, time.Minute, true, ""},
		{"nothing", 1_000_000, time.Minute, false, runtime.FailNoSubmission},
		{"crash", 1_000_000, time.Minute, false, runtime.FailRuntimeError},
		{"budget", 100, time.Minute, false, runtime.FailBudget},
		{"hang", 1_000_000, 2 * time.Second, false, runtime.FailTimeout},
	}
	for _, d := range dialects {
		for _, c := range cases {
			t.Run(d.runtime+"/"+c.scenario, func(t *testing.T) {
				h := newHarness(t, c.scenario, c.budget)
				o := h.run(d.runtime, genome(d.model, false), nil, c.timeout)
				if o.err != nil || o.res.Submitted != c.submitted || o.res.FailReason != c.reason {
					t.Fatalf("got %+v %v, want submitted=%v reason=%q", o.res, o.err, c.submitted, c.reason)
				}
				if c.scenario == "exit-diff" && (o.res.Summary != "Edited stub.txt." || !o.sink.has(runtime.KindEdit, "edit stub.txt")) {
					t.Errorf("exit-diff: summary %q, steps %v", o.res.Summary, o.sink.steps)
				}
			})
		}
	}
}
