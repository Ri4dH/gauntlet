package runtime

import (
	"context"
	"fmt"

	"gauntlet/internal/evolution"
	"gauntlet/internal/sandbox"
)

// Provision is what an attempt's agent container needs from its runtime.
// The zero value is the builtin default: the project image, no network.
type Provision struct {
	Image   string          // "" means the project image
	Network string          // "" means sandbox.NetworkNone
	Mounts  []sandbox.Mount // extra mounts (CLI runtimes: /gauntlet, read-only)
}

// ProvisionRequest describes the attempt a container is for.
type ProvisionRequest struct {
	AttemptID, AgentID string
	Genome             evolution.Genome
	Heldout            bool // a held-out run, billed to the system account
}

// Provisioner is implemented by runtimes whose agent containers differ from
// the builtin default. Provision is called before the container starts;
// Release once the attempt is over (it revokes credentials and removes
// files the runtime wrote for the attempt).
type Provisioner interface {
	Provision(ctx context.Context, req ProvisionRequest) (Provision, error)
	Release(attemptID string)
}

// AttemptTools are the tools an out-of-process agent (a CLI runtime) reaches
// through the MCP endpoint: ticket_info, subcontract and submit.
type AttemptTools struct {
	AttemptID string
	Ticket    TicketView
	// Instructions is the extra text ticket_info returns (budget, test command).
	Instructions string
	// Subcontract is nil when the genome may not subcontract.
	Subcontract func(ctx context.Context, req SubcontractRequest) (SubcontractResult, error)
	// SubcontractLimit is the most the attempt may still spend on subcontracts.
	SubcontractLimit int64
	// Submit ends the attempt with a summary. It fails if already submitted.
	Submit func(summary string) error
}

// CLI is a CLI runtime that can say which runtime names it serves.
type CLI interface {
	Runtime
	Provisioner
	Has(name string) bool
}

// Dispatch runs each attempt on its genome's runtime: the builtin one, or a
// CLI runtime (claude-code, codex). It is itself a Runtime and Provisioner.
type Dispatch struct {
	Builtin Runtime
	CLI     CLI // nil when no CLI runtime is configured
}

// NameOf is the runtime name of a genome ("builtin" when unset).
func NameOf(g evolution.Genome) string {
	if g.Runtime == "" {
		return "builtin"
	}
	return g.Runtime
}

func (d *Dispatch) cli(g evolution.Genome) bool {
	return d.CLI != nil && NameOf(g) != "builtin" && d.CLI.Has(g.Runtime)
}

// Name implements Runtime.
func (d *Dispatch) Name() string { return "dispatch" }

// Run implements Runtime. Review sessions always use the builtin runtime.
func (d *Dispatch) Run(ctx context.Context, spec AttemptSpec, sink ProgressSink) (AttemptResult, error) {
	if spec.Mode != ModeReview && d.cli(spec.Genome) {
		return d.CLI.Run(ctx, spec, sink)
	}
	if NameOf(spec.Genome) != "builtin" && spec.Mode != ModeReview {
		return AttemptResult{}, fmt.Errorf("runtime %q is not configured in gauntlet.yaml", spec.Genome.Runtime)
	}
	return d.Builtin.Run(ctx, spec, sink)
}

// Provision implements Provisioner.
func (d *Dispatch) Provision(ctx context.Context, req ProvisionRequest) (Provision, error) {
	if d.cli(req.Genome) {
		return d.CLI.Provision(ctx, req)
	}
	return Provision{}, nil
}

// Release implements Provisioner.
func (d *Dispatch) Release(attemptID string) {
	if d.CLI != nil {
		d.CLI.Release(attemptID)
	}
}

// StartAgent starts an attempt's agent container: the project image with no
// network for builtin genomes, or what the runtime provisions (a CLI image
// on the internal network, with /gauntlet mounted). release undoes the
// provisioning; call it once the attempt is over, after closing the handle.
func StartAgent(ctx context.Context, eng sandbox.Engine, rt Runtime, req ProvisionRequest, image, worktree, placeholder string,
	limits sandbox.Limits, labels map[string]string) (sandbox.Handle, func(), error) {
	var p Provision
	release := func() {}
	if pr, ok := rt.(Provisioner); ok {
		var err error
		if p, err = pr.Provision(ctx, req); err != nil {
			return nil, release, err
		}
		release = func() { pr.Release(req.AttemptID) }
	}
	if p.Image != "" {
		image = p.Image
	}
	network := p.Network
	if network == "" {
		network = sandbox.NetworkNone
	}
	spec := sandbox.AgentSpec(image, worktree, placeholder, limits, network, labels)
	spec.Mounts = append(spec.Mounts, p.Mounts...)
	h, err := eng.Start(ctx, spec)
	if err != nil {
		release()
		return nil, func() {}, err
	}
	return h, release, nil
}
