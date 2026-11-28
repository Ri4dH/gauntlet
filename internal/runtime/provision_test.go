package runtime

import (
	"context"
	"testing"

	"gauntlet/internal/evolution"
	"gauntlet/internal/sandbox"
)

type namedRT struct {
	name     string
	calls    []string
	released []string
}

func (r *namedRT) Name() string { return r.name }
func (r *namedRT) Run(_ context.Context, spec AttemptSpec, _ ProgressSink) (AttemptResult, error) {
	r.calls = append(r.calls, spec.AttemptID)
	return AttemptResult{Submitted: true}, nil
}
func (r *namedRT) Has(name string) bool { return name == "claude-code" }
func (r *namedRT) Provision(_ context.Context, req ProvisionRequest) (Provision, error) {
	return Provision{Image: "cli-image", Network: sandbox.InternalNetwork, Mounts: []sandbox.Mount{{Source: "/state/" + req.AttemptID, Target: "/gauntlet", ReadOnly: true}}}, nil
}
func (r *namedRT) Release(id string) { r.released = append(r.released, id) }

type specEngine struct{ spec sandbox.Spec }

func (e *specEngine) Start(_ context.Context, s sandbox.Spec) (sandbox.Handle, error) {
	e.spec = s
	return sandbox.NewUnsafeLocal("/tmp"), nil
}

func TestDispatchAndStartAgent(t *testing.T) {
	b, c := &namedRT{name: "builtin"}, &namedRT{name: "cli"}
	d := &Dispatch{Builtin: b, CLI: c}
	cliG, plain := evolution.DefaultGenome("m"), evolution.DefaultGenome("m")
	cliG.Runtime = "claude-code"
	ctx := context.Background()
	d.Run(ctx, AttemptSpec{AttemptID: "a1", Genome: cliG}, nil)
	d.Run(ctx, AttemptSpec{AttemptID: "a2", Genome: plain}, nil)
	d.Run(ctx, AttemptSpec{AttemptID: "r1", Genome: cliG, Mode: ModeReview}, nil) // reviews stay builtin
	if len(c.calls) != 1 || c.calls[0] != "a1" || len(b.calls) != 2 {
		t.Errorf("builtin %v, cli %v", b.calls, c.calls)
	}
	codex := cliG
	codex.Runtime = "codex"
	if _, err := d.Run(ctx, AttemptSpec{AttemptID: "a3", Genome: codex}, nil); err == nil {
		t.Error("an unconfigured runtime must fail")
	}

	e := &specEngine{}
	_, release, err := StartAgent(ctx, e, d, ProvisionRequest{AttemptID: "a1", Genome: cliG}, "project", "/wt", "/ph", sandbox.Limits{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.spec.Image != "cli-image" || e.spec.Network != sandbox.InternalNetwork || len(e.spec.Mounts) != 3 || e.spec.Mounts[2].Target != "/gauntlet" {
		t.Errorf("CLI container spec = %+v", e.spec)
	}
	release()
	if len(c.released) != 1 || c.released[0] != "a1" {
		t.Errorf("released = %v", c.released)
	}
	if _, _, err := StartAgent(ctx, e, d, ProvisionRequest{AttemptID: "a2", Genome: plain}, "project", "/wt", "/ph", sandbox.Limits{}, nil); err != nil {
		t.Fatal(err)
	}
	if e.spec.Image != "project" || e.spec.Network != sandbox.NetworkNone || len(e.spec.Mounts) != 2 {
		t.Errorf("builtin container spec = %+v", e.spec)
	}
}
