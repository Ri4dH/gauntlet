package season

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gauntlet/internal/api"
	"gauntlet/internal/config"
	"gauntlet/internal/meter"
	"gauntlet/internal/runtime"
	"gauntlet/internal/runtime/clirt"
	"gauntlet/internal/sandbox"
)

// Gateway ports, as seen from the internal network.
const (
	gatewayProxyPort = 8080
	gatewayMCPPort   = 8081
)

// CLIRuntimes lists the CLI runtimes the population's seeds use. Children
// inherit their runtime from a parent, so seeds decide.
func CLIRuntimes(seeds []config.GenomeSpec) []string {
	set := map[string]bool{}
	for _, seed := range seeds {
		if seed.Runtime != nil && *seed.Runtime != "" && *seed.Runtime != "builtin" {
			set[*seed.Runtime] = true
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// CLISetup is what WithCLI needs from a season or workspace runner.
type CLISetup struct {
	Global         config.Global
	Docker         *sandbox.Docker
	Meter          *meter.Meter
	Seeds          []config.GenomeSpec
	RunID          string // names the gateway
	Dir            string // the run directory
	Image          string // the project image (base of the CLI images)
	Limits         sandbox.Limits
	ProtectedGlobs []string
	TestCommand    string
	TestPatterns   []string
	Log            func(format string, args ...any)
}

// withCLI is WithCLI for a season run.
func (r *runner) withCLI(ctx context.Context, builtin runtime.Runtime) (runtime.Runtime, error) {
	rt, closers, err := WithCLI(ctx, builtin, CLISetup{Global: r.o.Global, Docker: r.o.Docker, Meter: r.meter,
		Seeds: r.s.Population.Seeds, RunID: r.runID, Dir: r.dir, Image: r.image, Limits: r.limits,
		ProtectedGlobs: r.s.ProtectedGlobs, TestCommand: AgentTestCommand, TestPatterns: r.s.TestCommandPatterns, Log: r.logf})
	r.closers = append(r.closers, closers...)
	return rt, err
}

// WithCLI returns builtin unchanged when no seed uses a CLI runtime.
// Otherwise it starts what CLI runtimes need (docs/architecture.md,
// "Runtimes"): the meter proxy and the MCP endpoint on host listeners, the
// internal network, the gateway that relays to them from that network, and
// the CLI images, and returns a runtime that dispatches by genome.
// The returned closers stop the endpoints and the gateway.
func WithCLI(ctx context.Context, builtin runtime.Runtime, o CLISetup) (rt runtime.Runtime, closers []func(), err error) {
	names := CLIRuntimes(o.Seeds)
	if len(names) == 0 {
		return builtin, nil, nil
	}
	d := o.Docker
	c := &cliBuild{o: o}
	defer func() { closers = c.closers }()
	images := map[string]string{}
	cfgs := map[string]config.Runtime{}
	for _, name := range names {
		cfg, ok := o.Global.Runtimes[name]
		if !ok {
			return nil, c.closers, fmt.Errorf("runtime %q is not configured in gauntlet.yaml", name)
		}
		cfgs[name] = cfg
		tag, err := c.buildCLIImage(ctx, name, cfg.CLIImage)
		if err != nil {
			return nil, c.closers, err
		}
		images[name] = tag
	}
	if err := d.EnsureInternalNetwork(ctx); err != nil {
		return nil, c.closers, err
	}
	listenHost, target, err := d.HostAddr(ctx)
	if err != nil {
		return nil, c.closers, err
	}
	tokens := meter.NewTokens()
	mcp := api.NewMCP()
	proxy := meter.NewProxy(o.Meter, tokens, meter.UpstreamsFromConfig(o.Global), nil)
	proxyPort, err := c.serve(listenHost, proxy)
	if err != nil {
		return nil, c.closers, err
	}
	mcpPort, err := c.serve(listenHost, mcp)
	if err != nil {
		return nil, c.closers, err
	}
	alias := gatewayAlias(o.RunID)
	gw, err := d.StartGateway(ctx, alias, []sandbox.Route{
		{Port: gatewayProxyPort, HostTarget: target, HostPort: proxyPort},
		{Port: gatewayMCPPort, HostTarget: target, HostPort: mcpPort},
	}, o.Limits)
	if err != nil {
		return nil, c.closers, err
	}
	c.closers = append(c.closers, func() { gw.Close(context.Background()) }) //nolint:errcheck // best effort
	cli, err := clirt.New(clirt.Options{Runtimes: cfgs, Images: images, Tokens: tokens, Refusals: o.Meter, Endpoint: mcp,
		ProxyURL: fmt.Sprintf("http://%s:%d", alias, gatewayProxyPort), MCPURL: fmt.Sprintf("http://%s:%d/mcp", alias, gatewayMCPPort),
		StateDir: filepath.Join(o.Dir, "cli"), ProtectedGlobs: o.ProtectedGlobs, TestCommand: o.TestCommand,
		TestPatterns: o.TestPatterns})
	if err != nil {
		return nil, c.closers, err
	}
	proxy.Bind = cli.Bind
	o.Log("CLI runtimes %s: proxy and MCP endpoint reachable at %s on %s", strings.Join(names, ", "), alias, sandbox.InternalNetwork)
	return &runtime.Dispatch{Builtin: builtin, CLI: cli}, c.closers, nil
}

// cliBuild collects what WithCLI starts.
type cliBuild struct {
	o       CLISetup
	closers []func()
}

// serve starts h on host:0 and returns the port.
func (c *cliBuild) serve(host string, h http.Handler) (int, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return 0, fmt.Errorf("listen for CLI runtimes: %w", err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			c.o.Log("CLI endpoint stopped: %v", err)
		}
	}()
	c.closers = append(c.closers, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(ctx) //nolint:errcheck // best effort
	})
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// buildCLIImage builds a runtime's cli_image Dockerfile on top of the
// project image (build arg BASE_IMAGE). An empty cli_image uses the project
// image as is.
func (c *cliBuild) buildCLIImage(ctx context.Context, name, dockerfile string) (string, error) {
	if dockerfile == "" {
		return c.o.Image, nil
	}
	abs, err := filepath.Abs(dockerfile)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("runtimes.%s.cli_image: %w", name, err)
	}
	dir := filepath.Dir(abs)
	hash, err := sandbox.ContextHash(dir)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(hash + "\x00" + c.o.Image + "\x00" + filepath.Base(abs)))
	tag := fmt.Sprintf("gauntlet/%s:%s", name, hex.EncodeToString(sum[:])[:12])
	c.o.Log("building the %s image %s (cached after the first run)", name, tag)
	return tag, c.o.Docker.BuildImageArgs(ctx, dir, filepath.Base(abs), tag, map[string]string{"BASE_IMAGE": c.o.Image}, nil)
}

var aliasBad = regexp.MustCompile(`[^a-z0-9-]+`)

// gatewayAlias is a DNS name unique to the run, so concurrent seasons do
// not share a gateway name on the internal network.
func gatewayAlias(runID string) string {
	a := "gw-" + strings.Trim(aliasBad.ReplaceAllString(strings.ToLower(runID), "-"), "-")
	if len(a) > 60 {
		sum := sha256.Sum256([]byte(runID))
		a = a[:48] + "-" + hex.EncodeToString(sum[:])[:8]
	}
	return a
}
