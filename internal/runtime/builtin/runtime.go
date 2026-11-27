// Package builtin is Gauntlet's own agent loop. The loop runs in the
// orchestrator; every tool runs inside the attempt's container. Genome trait
// limits are enforced here, in the tool layer.
package builtin

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gauntlet/internal/llm"
	"gauntlet/internal/meter"
	"gauntlet/internal/runtime"
)

// ClientFactory returns the (metered) LLM client for an attempt.
type ClientFactory func(spec runtime.AttemptSpec) llm.Client

// Options configures the builtin runtime.
type Options struct {
	Clients             ClientFactory
	ProtectedGlobs      []string
	TestCommandPatterns []string
	// AgentTestCommand is the visible test command as run inside /work.
	AgentTestCommand string
	// MaxTokens is the output cap per model turn (default 4096).
	MaxTokens int
}

// Runtime is the builtin runtime.
type Runtime struct {
	opts Options
}

// New returns a builtin runtime.
func New(o Options) (*Runtime, error) {
	if o.Clients == nil {
		return nil, errors.New("builtin runtime: a client factory is required")
	}
	if o.MaxTokens <= 0 {
		o.MaxTokens = 4096
	}
	return &Runtime{opts: o}, nil
}

// Name implements runtime.Runtime.
func (r *Runtime) Name() string { return "builtin" }

// attempt is the per-Run working set.
type attempt struct {
	spec  runtime.AttemptSpec
	st    *state
	fs    *fileOps
	sink  runtime.ProgressSink
	tools []llm.ToolDef
	err   error // first sink error
}

func (a *attempt) hasTool(name string) bool {
	for _, t := range a.tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

func (a *attempt) progress(ctx context.Context, kind, label string) {
	if err := a.sink.Progress(ctx, kind, label); err != nil && a.err == nil {
		a.err = err
	}
}

// Run implements runtime.Runtime. Agent failures are reported in the result
// with a nil error; a non-nil error means the orchestrator itself failed or
// the context was cancelled.
func (r *Runtime) Run(ctx context.Context, spec runtime.AttemptSpec, sink runtime.ProgressSink) (runtime.AttemptResult, error) {
	if spec.Container == nil || spec.Workspace == nil {
		return runtime.AttemptResult{}, errors.New("builtin runtime: container and workspace are required")
	}
	fs, err := newFileOps(spec.Container, spec.Workspace.Root())
	if err != nil {
		return runtime.AttemptResult{}, err
	}
	sess := spec.Session
	if sess == nil {
		sess = &runtime.Session{}
	}
	st, _ := sess.Data.(*state)
	if st == nil {
		st = &state{}
	}
	sess.Data = st
	review := spec.Mode == runtime.ModeReview
	a := &attempt{spec: spec, st: st, fs: fs, sink: sink, tools: toolsFor(spec.Genome, spec.Tools, review)}
	client := r.opts.Clients(spec)
	system := SystemPrompt(spec.Genome, r.opts.ProtectedGlobs, spec.Tools != nil)
	if review {
		system = ReviewPrompt(spec.Genome)
	}

	msgs := sess.Messages
	if len(msgs) == 0 {
		first := FirstMessage(spec.Ticket, r.opts.AgentTestCommand, spec.Budget)
		if review {
			first = ReviewMessage(spec.Ticket, r.opts.AgentTestCommand, spec.ReviewContext)
		}
		if allowance := runtime.SubcontractAllowance(spec.Genome, spec.Price); a.hasTool("subcontract") && allowance > 0 {
			first += fmt.Sprintf("You were awarded this ticket at %d credits. You may spend up to %d credits in total on subcontracts.\n", spec.Price, allowance)
		}
		msgs = []llm.Message{userText(first)}
	} else if len(spec.Feedback) > 0 {
		a.progress(ctx, runtime.KindRevise, "revise: "+spec.Feedback[0].Kind+" feedback")
		msgs = appendUser(msgs, llm.TextBlock(FeedbackMessage(spec.Feedback)))
	}
	result := func(res runtime.AttemptResult) (runtime.AttemptResult, error) {
		sess.Messages = msgs
		res.Session = sess
		res.TestFirst = st.TestFirst
		return res, a.err
	}

	meta := map[string]string{llm.MetaTicketID: spec.Ticket.ID}
	if a.hasTool("subcontract") {
		meta[llm.MetaSubcontractMax] = strconv.FormatInt(runtime.SubcontractAllowance(spec.Genome, spec.Price), 10)
	}
	for turn := 0; turn < spec.Genome.Traits.MaxTurns; turn++ {
		if err := ctx.Err(); err != nil {
			return failure(ctx, err, result)
		}
		resp, err := client.Complete(ctx, llm.Request{
			Model: spec.Genome.Model, System: system, Messages: msgs, Tools: a.tools,
			MaxTokens: r.opts.MaxTokens, Meta: meta,
		})
		if err != nil {
			return failure(ctx, err, result)
		}
		content := resp.Content
		if len(content) == 0 {
			content = []llm.Block{llm.TextBlock("(no response)")}
		}
		msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: content})
		uses := resp.ToolUses()
		if len(uses) == 0 {
			a.progress(ctx, runtime.KindThink, firstLine(resp.Text()))
			msgs = append(msgs, userText("Continue by calling a tool. Call submit when you are finished."))
			continue
		}
		var blocks []llm.Block
		var done *outcome
		for _, u := range uses {
			if done != nil {
				blocks = append(blocks, llm.ToolResultBlock(u.ToolUseID, "ignored: the attempt was already submitted", true))
				continue
			}
			out, err := r.dispatch(ctx, a, u)
			if err != nil {
				return failure(ctx, err, result)
			}
			blocks = append(blocks, llm.ToolResultBlock(u.ToolUseID, out.text, out.isError))
			if out.submitted {
				done = &out
			}
		}
		if done == nil && spec.Genome.Traits.Planning == "detailed" && st.Plan != nil && (turn+1)%planReminderEvery == 0 {
			blocks = append(blocks, llm.TextBlock("Reminder of your plan:\n- "+strings.Join(st.Plan, "\n- ")))
		}
		msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: blocks})
		if a.err != nil {
			return result(runtime.AttemptResult{FailReason: runtime.FailRuntimeError})
		}
		if done != nil {
			return result(runtime.AttemptResult{Submitted: true, Summary: done.summary, Final: done.final})
		}
	}
	return result(runtime.AttemptResult{FailReason: runtime.FailNoSubmission})
}

// failure maps an error from a model call or tool to a fail reason.
func failure(ctx context.Context, err error, result func(runtime.AttemptResult) (runtime.AttemptResult, error)) (runtime.AttemptResult, error) {
	switch {
	case errors.Is(err, meter.ErrBudgetExhausted):
		return result(runtime.AttemptResult{FailReason: runtime.FailBudget})
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return result(runtime.AttemptResult{FailReason: runtime.FailTimeout})
	case errors.Is(err, context.Canceled):
		res, _ := result(runtime.AttemptResult{FailReason: runtime.FailRuntimeError})
		return res, err
	default:
		res, _ := result(runtime.AttemptResult{FailReason: runtime.FailRuntimeError})
		res.Summary = llm.Redact(fmt.Sprintf("runtime error: %v", err))
		return res, nil
	}
}

func userText(s string) llm.Message {
	return llm.Message{Role: llm.RoleUser, Content: []llm.Block{llm.TextBlock(s)}}
}

// appendUser adds blocks to the last message if it is a user message (to keep
// roles alternating), or appends a new user message.
func appendUser(msgs []llm.Message, blocks ...llm.Block) []llm.Message {
	if n := len(msgs); n > 0 && msgs[n-1].Role == llm.RoleUser {
		last := msgs[n-1]
		last.Content = append(append([]llm.Block(nil), last.Content...), blocks...)
		return append(append([]llm.Message(nil), msgs[:n-1]...), last)
	}
	return append(msgs, llm.Message{Role: llm.RoleUser, Content: blocks})
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return "thinking"
	}
	return s
}
