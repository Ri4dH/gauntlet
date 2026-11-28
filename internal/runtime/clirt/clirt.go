// Package clirt is the generic CLI runtime (docs/architecture.md,
// "Runtimes"): it runs a coding CLI such as Claude Code or Codex inside the
// attempt's container, driven by the command and env templates in
// gauntlet.yaml. The CLI reaches models only through the meter proxy, with
// a per-attempt token as its API key, and Gauntlet's tools (ticket_info,
// subcontract, submit) through the MCP endpoint. Its event stream becomes
// AttemptProgress.
package clirt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/meter"
	"gauntlet/internal/runtime"
	"gauntlet/internal/sandbox"
)

// Endpoint is the MCP endpoint (api.MCP): it serves an attempt's tools to
// requests that carry the attempt token.
type Endpoint interface {
	Register(token string, tools runtime.AttemptTools) (unregister func())
}

// RefusalWatch reports whether the meter refused an attempt's call for
// budget (meter.Meter).
type RefusalWatch interface {
	Refused(attemptID string) bool
}

// Options configure the runtime.
type Options struct {
	// Runtimes are the CLI templates from gauntlet.yaml (claude-code, codex).
	Runtimes map[string]config.Runtime
	// Images maps a runtime name to its built CLI image ("" or missing: the
	// project image).
	Images         map[string]string
	Tokens         *meter.Tokens
	Refusals       RefusalWatch // may be nil
	Endpoint       Endpoint
	ProxyURL       string // as seen from the container
	MCPURL         string // as seen from the container
	StateDir       string // host directory for the per-attempt /gauntlet mounts
	ProtectedGlobs []string
	TestCommand    string
	TestPatterns   []string
}

// Runtime runs CLI-runtime attempts.
type Runtime struct {
	o  Options
	mu sync.Mutex
	at map[string]*attemptState
}

type attemptState struct {
	token  string
	dir    string
	runCtx context.Context // the running turn's context (for Bind)
}

const (
	mountPoint = "/gauntlet"
	maxSummary = 1000
	stderrCap  = 64 << 10
)

var attemptIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

// New validates the templates and returns a runtime.
func New(o Options) (*Runtime, error) {
	if o.Tokens == nil || o.Endpoint == nil || o.StateDir == "" || o.ProxyURL == "" || o.MCPURL == "" {
		return nil, errors.New("clirt: tokens, endpoint, state dir, proxy URL and MCP URL are required")
	}
	for name, rt := range o.Runtimes {
		if err := checkTemplates(rt.Command, rt.Env); err != nil {
			return nil, fmt.Errorf("clirt: runtimes.%s: %w", name, err)
		}
		if _, err := NewParser(rt.ProgressParser, nil); err != nil {
			return nil, fmt.Errorf("clirt: runtimes.%s: %w", name, err)
		}
	}
	if err := os.MkdirAll(o.StateDir, 0o700); err != nil {
		return nil, err
	}
	return &Runtime{o: o, at: map[string]*attemptState{}}, nil
}

// Name implements runtime.Runtime.
func (r *Runtime) Name() string { return "cli" }

// Has reports whether name is a configured CLI runtime.
func (r *Runtime) Has(name string) bool { _, ok := r.o.Runtimes[name]; return ok }

// Provision implements runtime.Provisioner: it issues the attempt token
// (allowed the genome's model and the runtime's extra models) and writes
// /gauntlet/mcp.json; the container joins the internal network.
func (r *Runtime) Provision(_ context.Context, req runtime.ProvisionRequest) (runtime.Provision, error) {
	cfg, ok := r.o.Runtimes[req.Genome.Runtime]
	if !ok {
		return runtime.Provision{}, fmt.Errorf("clirt: runtime %q is not configured", req.Genome.Runtime)
	}
	if !attemptIDRe.MatchString(req.AttemptID) {
		return runtime.Provision{}, fmt.Errorf("clirt: invalid attempt id %q", req.AttemptID)
	}
	models := append([]string{req.Genome.Model}, cfg.AllowedExtraModels...)
	grant := meter.Grant{AgentID: req.AgentID, AttemptID: req.AttemptID, Models: models}
	if req.Heldout {
		grant.Purpose = "heldout"
	}
	tok, err := r.o.Tokens.Issue(grant)
	if err != nil {
		return runtime.Provision{}, err
	}
	dir, err := sandbox.SafeJoin(r.o.StateDir, req.AttemptID)
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err == nil {
		err = writeMCPConfig(dir, r.o.MCPURL, tok)
	}
	if err != nil {
		r.o.Tokens.Revoke(tok)
		return runtime.Provision{}, fmt.Errorf("clirt: prepare %s: %w", req.AttemptID, err)
	}
	r.mu.Lock()
	r.at[req.AttemptID] = &attemptState{token: tok, dir: dir}
	r.mu.Unlock()
	return runtime.Provision{Image: r.o.Images[req.Genome.Runtime], Network: sandbox.InternalNetwork,
		Mounts: []sandbox.Mount{{Source: dir, Target: mountPoint, ReadOnly: true}}}, nil
}

func writeMCPConfig(dir, url, token string) error {
	cfg := map[string]any{"mcpServers": map[string]any{"gauntlet": map[string]any{
		"type": "http", "url": url, "headers": map[string]string{"Authorization": "Bearer " + token}}}}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	return os.WriteFile(filepath.Join(dir, "mcp.json"), b, 0o600)
}

// Release implements runtime.Provisioner.
func (r *Runtime) Release(attemptID string) {
	r.mu.Lock()
	st := r.at[attemptID]
	delete(r.at, attemptID)
	r.mu.Unlock()
	r.o.Tokens.RevokeAttempt(attemptID)
	if st != nil {
		os.RemoveAll(st.dir) //nolint:errcheck // best effort; the run directory is kept anyway
	}
}

// Bind gives a metered call (meter.Proxy.Bind) the recorder of its attempt's
// running turn, so its events are recorded with the attempt's others.
func (r *Runtime) Bind(ctx context.Context, g meter.Grant) context.Context {
	r.mu.Lock()
	st := r.at[g.AttemptID]
	r.mu.Unlock()
	if st == nil || st.runCtx == nil {
		return ctx
	}
	if rec, ok := events.RecorderFrom(st.runCtx); ok {
		return events.WithRecorder(ctx, rec)
	}
	return ctx
}

// Run implements runtime.Runtime: one turn of the CLI. The attempt is
// submitted when the agent calls the submit tool, or when the CLI exits
// with code 0 and the worktree has a diff.
func (r *Runtime) Run(ctx context.Context, spec runtime.AttemptSpec, sink runtime.ProgressSink) (runtime.AttemptResult, error) {
	cfg, ok := r.o.Runtimes[spec.Genome.Runtime]
	if !ok {
		return runtime.AttemptResult{}, fmt.Errorf("clirt: runtime %q is not configured", spec.Genome.Runtime)
	}
	if spec.Mode == runtime.ModeReview {
		return runtime.AttemptResult{}, errors.New("clirt: reviews run on the builtin runtime")
	}
	if spec.Container == nil || spec.Workspace == nil {
		return runtime.AttemptResult{}, errors.New("clirt: container and workspace are required")
	}
	r.mu.Lock()
	st := r.at[spec.AttemptID]
	if st != nil {
		st.runCtx = ctx
	}
	r.mu.Unlock()
	if st == nil {
		return runtime.AttemptResult{}, fmt.Errorf("clirt: attempt %s was not provisioned", spec.AttemptID)
	}
	defer func() { r.mu.Lock(); st.runCtx = nil; r.mu.Unlock() }()

	sess := spec.Session
	if sess == nil {
		sess = &runtime.Session{}
	}
	turns, _ := sess.Data.(int)
	sess.Data = turns + 1

	var sub submission
	unregister := r.o.Endpoint.Register(st.token, r.tools(ctx, spec, &sub))
	defer unregister()

	subOK := spec.Tools != nil && spec.Genome.SubcontractPolicy.Enabled
	system := SystemAddendum(spec.Genome, r.o.ProtectedGlobs, subOK)
	prompt := Prompt(spec, r.o.TestCommand, turns > 0)
	if err := os.WriteFile(filepath.Join(st.dir, "prompt.md"), []byte(prompt), 0o600); err != nil {
		return runtime.AttemptResult{}, err
	}
	if err := os.WriteFile(filepath.Join(st.dir, "system.md"), []byte(system), 0o600); err != nil {
		return runtime.AttemptResult{}, err
	}
	v := Vars{Prompt: prompt, PromptFile: mountPoint + "/prompt.md", SystemAddendum: system, SystemFile: mountPoint + "/system.md",
		Model: spec.Genome.Model, MaxTurns: strconv.Itoa(max(1, spec.Genome.Traits.MaxTurns)), ProxyURL: r.o.ProxyURL,
		MCPURL: r.o.MCPURL, MCPConfig: mountPoint + "/mcp.json", AttemptToken: st.token}
	argv, err := renderCommand(cfg.Command, v)
	if err != nil {
		return runtime.AttemptResult{}, fmt.Errorf("clirt: %w", err)
	}
	env, err := renderEnv(cfg.Env, v)
	if err != nil {
		return runtime.AttemptResult{}, fmt.Errorf("clirt: %w", err)
	}
	parser, err := NewParser(cfg.ProgressParser, r.o.TestPatterns)
	if err != nil {
		return runtime.AttemptResult{}, err
	}
	lines := &lineWriter{fn: func(line []byte) {
		for _, s := range parser.Line(line) {
			sink.Progress(ctx, s.Kind, s.Label) //nolint:errcheck // progress is best effort
		}
	}}
	// An empty, closed stdin: some CLIs (Codex) read extra input from a
	// non-terminal stdin and would otherwise wait forever.
	res, err := spec.Container.Exec(ctx, sandbox.ExecRequest{Cmd: argv, Env: env, Workdir: "/work", Stdin: []byte{}, Stdout: lines,
		MaxOutput: stderrCap})
	lines.flush()
	out := runtime.AttemptResult{Session: sess}
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			out.FailReason = runtime.FailTimeout
			return out, nil
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, fmt.Errorf("clirt: run %s: %w", argv[0], err)
	}
	if summary, done := sub.get(); done {
		out.Submitted, out.Summary = true, summary
		return out, nil
	}
	text, cliErr := parser.Result()
	switch {
	case res.TimedOut:
		out.FailReason = runtime.FailTimeout
	case r.o.Refusals != nil && r.o.Refusals.Refused(spec.AttemptID):
		out.FailReason = runtime.FailBudget
	case res.ExitCode != 0 || cliErr:
		out.FailReason = runtime.FailRuntimeError
		out.Summary = tail(string(res.Output), maxSummary) // stderr, for diagnosing the CLI
	default:
		diff, err := spec.Workspace.Diff(ctx)
		if err != nil {
			return out, fmt.Errorf("clirt: diff: %w", err)
		}
		if len(bytes.TrimSpace([]byte(diff))) == 0 {
			out.FailReason = runtime.FailNoSubmission
			return out, nil
		}
		out.Submitted, out.Summary = true, truncate(text, maxSummary)
	}
	return out, nil
}

// tools are the MCP tools of one turn. Subcontract calls run with the turn's
// context, so their events go with the attempt's.
func (r *Runtime) tools(ctx context.Context, spec runtime.AttemptSpec, sub *submission) runtime.AttemptTools {
	t := runtime.AttemptTools{AttemptID: spec.AttemptID, Ticket: spec.Ticket, Instructions: instructions(spec, r.o.TestCommand),
		Submit: sub.submit}
	if spec.Tools != nil && spec.Genome.SubcontractPolicy.Enabled {
		t.SubcontractLimit = runtime.SubcontractAllowance(spec.Genome, spec.Price)
		host := spec.Tools
		t.Subcontract = func(_ context.Context, req runtime.SubcontractRequest) (runtime.SubcontractResult, error) {
			return host.Subcontract(ctx, req)
		}
	}
	return t
}

// submission is set by the submit tool.
type submission struct {
	mu      sync.Mutex
	done    bool
	summary string
}

func (s *submission) submit(summary string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return errors.New("already submitted")
	}
	s.done, s.summary = true, truncate(summary, maxSummary)
	return nil
}

func (s *submission) get() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.summary, s.done
}

// tail keeps the last n runes of s.
func tail(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[len(r)-n:])
	}
	return s
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// lineWriter splits a byte stream into lines. Over-long lines (a CLI
// echoing a whole file) are dropped rather than buffered without bound.
type lineWriter struct {
	buf  []byte
	skip bool
	fn   func([]byte)
}

const maxLine = 4 << 20

func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			if !w.skip {
				w.buf = append(w.buf, p...)
				if len(w.buf) > maxLine {
					w.buf, w.skip = nil, true
				}
			}
			break
		}
		if !w.skip {
			w.buf = append(w.buf, p[:i]...)
			if line := bytes.TrimSpace(w.buf); len(line) > 0 {
				w.fn(line)
			}
		}
		w.buf, w.skip = w.buf[:0], false
		p = p[i+1:]
	}
	return n, nil
}

func (w *lineWriter) flush() {
	if line := bytes.TrimSpace(w.buf); len(line) > 0 && !w.skip {
		w.fn(line)
	}
	w.buf = nil
}
