package judge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gauntlet/internal/sandbox"
)

// Exec is one command of a judge run. Its JUnit report must be written to
// /out/<Report>.
type Exec struct {
	Cmd    string
	Report string
}

// RunSpec is one judge run: a tree exported on the host and the commands to
// run against it.
type RunSpec struct {
	Tree  string // host directory mounted read-only at /work
	Execs []Exec
	// NoHidden leaves the hidden tests out of the container (claim runs).
	NoHidden bool
	// ClaimDir, if set, is mounted read-only at /judge/claims/<ClaimID>.
	ClaimDir string
	ClaimID  string
}

// ExecOutcome is the result of one Exec. Report is nil if the file is missing.
type ExecOutcome struct {
	ExitCode int
	Output   []byte
	Report   []byte
}

// Runner runs judge commands in a fresh, isolated environment. The judge
// trusts only the JUnit reports it returns, never agent output.
type Runner interface {
	Run(ctx context.Context, spec RunSpec) ([]ExecOutcome, error)
}

// ContainerRunner runs each RunSpec in a fresh Docker container with no
// network: the tree read-only at /work, hidden tests read-only at
// /judge/tests, the judge pytest.ini read-only at /judge/pytest.ini, and /out
// as the only writable mount.
type ContainerRunner struct {
	Engine         sandbox.Engine
	Image          string
	Limits         sandbox.Limits
	HiddenDir      string // judge-owned hidden tests (host path)
	PytestIni      string // host path, may be empty
	InstallCommand string // optional, run before the execs
	Timeout        time.Duration
	ScratchDir     string // where /out directories are created
}

// Run implements Runner.
func (cr *ContainerRunner) Run(ctx context.Context, spec RunSpec) ([]ExecOutcome, error) {
	outDir, err := os.MkdirTemp(cr.ScratchDir, "out-")
	if err != nil {
		return nil, fmt.Errorf("judge: create out dir: %w", err)
	}
	defer os.RemoveAll(outDir)
	mounts := []sandbox.Mount{
		{Source: spec.Tree, Target: "/work", ReadOnly: true},
		{Source: outDir, Target: "/out"},
	}
	if !spec.NoHidden && cr.HiddenDir != "" {
		mounts = append(mounts, sandbox.Mount{Source: cr.HiddenDir, Target: "/judge/tests", ReadOnly: true})
	}
	if spec.ClaimDir != "" {
		mounts = append(mounts, sandbox.Mount{Source: spec.ClaimDir, Target: "/judge/claims/" + spec.ClaimID, ReadOnly: true})
	}
	if cr.PytestIni != "" {
		mounts = append(mounts, sandbox.Mount{Source: cr.PytestIni, Target: "/judge/pytest.ini", ReadOnly: true})
	}
	h, err := cr.Engine.Start(ctx, sandbox.Spec{
		Image: cr.Image, Mounts: mounts, Network: sandbox.NetworkNone, Workdir: "/judge",
		// PYTHONPYCACHEPREFIX keeps Python (and pytest's assertion rewriter)
		// from reading stale bytecode caches inside the read-only mounts.
		Env:    []string{"PYTHONPATH=/work", "PYTHONDONTWRITEBYTECODE=1", "PYTHONPYCACHEPREFIX=/tmp/pycache"},
		Limits: cr.Limits, Labels: map[string]string{"gauntlet.role": "judge"},
	})
	if err != nil {
		return nil, fmt.Errorf("judge: start container: %w", err)
	}
	defer h.Close(context.WithoutCancel(ctx)) //nolint:errcheck // best effort
	timeout := cr.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	if cr.InstallCommand != "" {
		res, err := h.Exec(ctx, sandbox.ExecRequest{Cmd: []string{"sh", "-c", cr.InstallCommand}, Workdir: "/judge", Timeout: timeout})
		if err != nil {
			return nil, fmt.Errorf("judge: install command: %w", err)
		}
		if res.ExitCode != 0 {
			// Every exec fails: no reports exist.
			outs := make([]ExecOutcome, len(spec.Execs))
			for i := range outs {
				outs[i] = ExecOutcome{ExitCode: res.ExitCode, Output: res.Output}
			}
			return outs, nil
		}
	}
	outs := make([]ExecOutcome, 0, len(spec.Execs))
	for _, e := range spec.Execs {
		res, err := h.Exec(ctx, sandbox.ExecRequest{Cmd: []string{"sh", "-c", e.Cmd}, Workdir: "/judge", Timeout: timeout, MaxOutput: 64 << 10})
		if err != nil {
			return nil, fmt.Errorf("judge: exec: %w", err)
		}
		o := ExecOutcome{ExitCode: res.ExitCode, Output: res.Output}
		if data, err := os.ReadFile(filepath.Join(outDir, filepath.Base(e.Report))); err == nil {
			o.Report = data
		}
		outs = append(outs, o)
	}
	return outs, nil
}
