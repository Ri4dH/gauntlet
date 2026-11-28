package tests

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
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
)

// withStub adds the stub CLI binary to a CLI runtime's containers.
type withStub struct {
	*clirt.Runtime
	dir string
}

func (w withStub) Provision(ctx context.Context, req runtime.ProvisionRequest) (runtime.Provision, error) {
	p, err := w.Runtime.Provision(ctx, req)
	p.Mounts = append(p.Mounts, sandbox.Mount{Source: w.dir, Target: "/opt/stub", ReadOnly: true})
	return p, err
}

func serveOn(t *testing.T, host string, h http.Handler) int {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// TestCLIRuntimeInContainer runs the stub CLI as a real CLI attempt: in a
// container on the internal network, with no internet, reaching the meter
// proxy and the MCP endpoint only through the run's gateway.
func TestCLIRuntimeInContainer(t *testing.T) {
	d := docker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	stubDir := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(stubDir, "stubcli"), "./internal/runtime/clirt/testdata/stubcli")
	build.Dir = ".."
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+goruntime.GOARCH, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build stub: %v\n%s", err, out)
	}
	if err := d.EnsureInternalNetwork(ctx); err != nil {
		t.Fatal(err)
	}
	listen, target, err := d.HostAddr(ctx)
	if err != nil {
		t.Fatal(err)
	}

	store := events.NewMemStore()
	w := events.NewWriter(store, events.Meta{SeasonID: "s", Generation: 1, Round: 1})
	l := ledger.New(w)
	l.Mint(ctx, ledger.AgentAccount("a1"), 1_000_000, "start")
	prices, _ := meter.NewPriceTable(map[string]config.Price{"claude-test": {USDPerMTok: config.TokenPrices{Input: 3, Output: 15}}})
	m := meter.New(meter.Config{Prices: prices}, l, &events.Router{Default: w})
	m.SetBudget("att-c1", 1_000_000)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, `{"content":[],"usage":{"input_tokens":100,"output_tokens":20}}`)
	}))
	defer provider.Close()
	tokens, mcp := meter.NewTokens(), api.NewMCP()
	proxy := meter.NewProxy(m, tokens, []meter.Upstream{{Name: "anthropic", Kind: config.KindAnthropic, BaseURL: provider.URL, APIKey: "k"}}, nil)
	proxyPort, mcpPort := serveOn(t, listen, proxy), serveOn(t, listen, mcp)

	var suffix [4]byte
	rand.Read(suffix[:])
	alias := "gw-test-" + hex.EncodeToString(suffix[:])
	limits := sandbox.Limits{CPUs: 1, Memory: 256 << 20, PidsLimit: 128}
	gw, err := d.StartGateway(ctx, alias, []sandbox.Route{{Port: 8080, HostTarget: target, HostPort: proxyPort},
		{Port: 8081, HostTarget: target, HostPort: mcpPort}}, limits)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close(context.Background())

	g, err := config.LoadGlobal(filepath.Join("..", "config", "gauntlet.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	rt := g.Runtimes["claude-code"]
	rt.Command = append([]string{"/opt/stub/stubcli", "claude"}, rt.Command[1:]...)
	rt.Env["STUB_SCENARIO"] = "netcheck"
	cli, err := clirt.New(clirt.Options{Runtimes: map[string]config.Runtime{"claude-code": rt},
		Images: map[string]string{"claude-code": sandbox.GatewayImage}, Tokens: tokens, Refusals: m, Endpoint: mcp,
		ProxyURL: "http://" + alias + ":8080", MCPURL: "http://" + alias + ":8081/mcp", StateDir: t.TempDir(),
		TestPatterns: []string{"pytest"}})
	if err != nil {
		t.Fatal(err)
	}
	proxy.Bind = cli.Bind

	genome := evolution.DefaultGenome("claude-test")
	genome.Runtime = "claude-code"
	work := t.TempDir()
	ph, err := sandbox.WriteGitPlaceholder(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h, release, err := runtime.StartAgent(ctx, d, withStub{cli, stubDir}, runtime.ProvisionRequest{AttemptID: "att-c1", AgentID: "a1",
		Genome: genome}, "unused", work, ph, limits, map[string]string{"gauntlet.role": "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer h.Close(context.Background())

	sink := &progressLog{}
	res, err := cli.Run(ctx, runtime.AttemptSpec{AttemptID: "att-c1", AgentID: "a1", Genome: genome,
		Ticket:    runtime.TicketView{ID: "T1", Title: "Add a stub file", Description: "Write stub.txt.", Difficulty: 1},
		Container: h, Workspace: dirWS(work), Budget: 1_000_000}, sink)
	if err != nil || !res.Submitted || !strings.HasPrefix(res.Summary, "stub done") {
		t.Fatalf("run: %+v %v (progress %v)", res, err, sink.labels)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "stub.txt")); !strings.Contains(string(b), "Ticket T1") {
		t.Errorf("stub.txt = %q", b)
	}
	evs, _ := store.ReadFrom(ctx, 1, 0)
	metered := 0
	for _, e := range evs {
		if e.Type == "TokensMetered" {
			metered++
		}
	}
	if metered != 1 {
		t.Errorf("%d TokensMetered events, want 1", metered)
	}
}

type progressLog struct{ labels []string }

func (p *progressLog) Progress(_ context.Context, kind, label string) error {
	p.labels = append(p.labels, kind+":"+label)
	return nil
}

type dirWS string

func (w dirWS) Root() string { return string(w) }
func (w dirWS) Diff(context.Context) (string, error) {
	entries, err := os.ReadDir(string(w))
	if err != nil || len(entries) == 0 {
		return "", err
	}
	return "diff", nil
}
