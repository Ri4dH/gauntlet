package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"gauntlet/internal/api"
	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
	"gauntlet/internal/meter"
)

// request is one user request and its draft.
type request struct {
	id, text  string
	draft     api.Draft
	confirmed bool
}

// ticketInfo is what the runner keeps about a confirmed ticket.
type ticketInfo struct {
	title      string
	difficulty int
	merged     string // merge commit once merged
}

// command is a user action the loop applies between rounds, so it never
// races a round in progress.
type command struct {
	kind   string // ticket | decide | claim | bug
	id     string // ticket, attempt or claim
	text   string // reason or bug report
	accept bool
	ticket api.Draft
	reqID  string
}

func (r *Runner) enqueue(c command) {
	r.mu.Lock()
	r.cmds = append(r.cmds, c)
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

const ticketWriterSystem = `You turn a user's request into one ticket for software engineer agents working on the repository below.
Reply with only a JSON object:
{"title": "<= 80 chars", "description": "<= 3000 chars: what to change and why",
 "acceptance_criteria": ["<= 300 chars each, testable", "..."], "difficulty": 1-5, "bounty": 0, "files_hint": ["path"]}
Use bounty 0 for the default. Do not invent requirements the user did not ask for.`

// Request implements api.Workspace: it records the request, asks the ticket
// writer for a draft and records TicketDraftProposed.
func (r *Runner) Request(ctx context.Context, text string) (api.RequestReply, error) {
	text = strings.TrimSpace(text)
	if text == "" || utf8.RuneCountInString(text) > api.MaxRequestText {
		return api.RequestReply{}, fmt.Errorf("%w: the request must be 1..%d characters", api.ErrInvalid, api.MaxRequestText)
	}
	r.mu.Lock()
	r.nextReq++
	id := fmt.Sprintf("R%d", r.nextReq)
	r.requests[id] = &request{id: id, text: text}
	r.mu.Unlock()
	if err := r.rec.Record(ctx, events.ActorUser, events.UserRequestReceived{RequestID: id, Text: text}); err != nil {
		return api.RequestReply{}, err
	}
	draft, err := r.writeTicket(ctx, text)
	if err != nil {
		return api.RequestReply{}, err
	}
	r.mu.Lock()
	r.requests[id].draft = draft
	r.mu.Unlock()
	ev := events.TicketDraftProposed{RequestID: id, Draft: events.TicketDraft{Title: draft.Title, Description: draft.Description,
		AcceptanceCriteria: draft.AcceptanceCriteria, Difficulty: draft.Difficulty, Bounty: draft.Bounty}}
	if err := r.rec.Record(ctx, events.ActorSystem, ev); err != nil {
		return api.RequestReply{}, err
	}
	return api.RequestReply{RequestID: id, Draft: draft}, nil
}

// writeTicket is the ticket-writer system call (purpose ticket_writer).
func (r *Runner) writeTicket(ctx context.Context, text string) (api.Draft, error) {
	files, readme := r.repoContext(ctx)
	system := ticketWriterSystem + "\n\nRepository files (depth 3):\n" + files
	if readme != "" {
		system += "\n\nREADME excerpt:\n" + readme
	}
	client := r.meter.Client(r.llm, meter.Scope{Purpose: "ticket_writer"})
	var last error
	for try := 0; try < 2; try++ {
		resp, err := client.Complete(ctx, llm.Request{Model: r.w.TicketWriterModel, System: system, MaxTokens: 2000,
			Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.Block{llm.TextBlock(text)}}}})
		if err != nil {
			return api.Draft{}, fmt.Errorf("ticket writer: %w", err)
		}
		d, err := parseDraft(resp.Text())
		if err == nil {
			d.Bounty = r.capBounty(d.Bounty, d.Difficulty)
			return d, nil
		}
		last = err
	}
	return api.Draft{}, fmt.Errorf("ticket writer gave no valid draft: %w", last)
}

func parseDraft(text string) (api.Draft, error) {
	text = strings.TrimSpace(text)
	if i, j := strings.Index(text, "{"), strings.LastIndex(text, "}"); i >= 0 && j > i {
		text = text[i : j+1]
	}
	var d struct {
		api.Draft
		FilesHint []string `json:"files_hint"`
	}
	if err := json.Unmarshal([]byte(text), &d); err != nil {
		return api.Draft{}, err
	}
	if d.AcceptanceCriteria == nil {
		d.AcceptanceCriteria = []string{}
	}
	return d.Draft, d.Draft.Validate()
}

// capBounty applies the default (difficulty × base_rate) and the
// per-request cap (per_request_max_usd).
func (r *Runner) capBounty(bounty int64, difficulty int) int64 {
	if bounty <= 0 {
		bounty = int64(difficulty) * r.w.Economy.BaseRate
	}
	return min(bounty, ledger.USDToCredits(r.w.Budget.PerRequestMaxUSD))
}

// repoContext is the file list (depth 3, capped) and the README excerpt
// (<= 4 KB) of the integration branch.
func (r *Runner) repoContext(ctx context.Context) (string, string) {
	out, err := r.clone.Git(ctx, "ls-tree", "-r", "--name-only", r.w.IntegrationBranch)
	if err != nil {
		return "", ""
	}
	var files []string
	for _, f := range strings.Split(strings.TrimSpace(out), "\n") {
		if f != "" && strings.Count(f, "/") < 3 {
			files = append(files, f)
		}
		if len(files) >= 300 {
			files = append(files, "…")
			break
		}
	}
	var readme string
	for _, name := range []string{"README.md", "README.rst", "README.txt", "README"} {
		if b, ok, err := r.clone.FileAt(ctx, r.w.IntegrationBranch, name); err == nil && ok {
			readme = string(b)
			if len(readme) > 4096 {
				readme = readme[:4096]
			}
			break
		}
	}
	return strings.Join(files, "\n"), readme
}

// Confirm implements api.Workspace: the (edited) draft becomes a ticket at
// the next round boundary.
func (r *Runner) Confirm(_ context.Context, requestID string, d api.Draft) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	req, ok := r.requests[requestID]
	switch {
	case !ok:
		return "", fmt.Errorf("%w: request %s", api.ErrNotFound, requestID)
	case req.confirmed:
		return "", fmt.Errorf("%w: request %s is already confirmed", api.ErrConflict, requestID)
	case r.banner != "" && strings.HasPrefix(r.banner, "budget"):
		return "", fmt.Errorf("%w: %s", api.ErrConflict, r.banner)
	}
	req.confirmed = true
	d.Bounty = r.capBounty(d.Bounty, d.Difficulty)
	r.nextTkt++
	id := fmt.Sprintf("W%d", r.nextTkt)
	r.tickets[id] = &ticketInfo{title: d.Title, difficulty: d.Difficulty}
	r.cmds = append(r.cmds, command{kind: "ticket", id: id, ticket: d, reqID: requestID})
	select {
	case r.wake <- struct{}{}:
	default:
	}
	return id, nil
}

// Decide implements api.Workspace.
func (r *Runner) Decide(_ context.Context, attemptID, decision, reason string) error {
	r.mu.Lock()
	waiting := r.awaiting[attemptID]
	r.mu.Unlock()
	if !waiting {
		return fmt.Errorf("%w: attempt %s is not awaiting a decision", api.ErrConflict, attemptID)
	}
	r.enqueue(command{kind: "decide", id: attemptID, accept: decision == "accept", text: reason})
	return nil
}

// DecideClaim implements api.Workspace.
func (r *Runner) DecideClaim(_ context.Context, claimID string, valid bool) error {
	r.mu.Lock()
	waiting := r.disputed[claimID]
	r.mu.Unlock()
	if !waiting {
		return fmt.Errorf("%w: claim %s is not waiting for you", api.ErrConflict, claimID)
	}
	r.enqueue(command{kind: "claim", id: claimID, accept: valid})
	return nil
}

// ReportBug implements api.Workspace: a bug on a merged ticket.
func (r *Runner) ReportBug(_ context.Context, ticketID, text string) error {
	r.mu.Lock()
	t, ok := r.tickets[ticketID]
	merged := ok && t.merged != ""
	r.mu.Unlock()
	switch {
	case !ok:
		return fmt.Errorf("%w: ticket %s", api.ErrNotFound, ticketID)
	case !merged:
		return fmt.Errorf("%w: ticket %s is not merged", api.ErrConflict, ticketID)
	}
	r.enqueue(command{kind: "bug", id: ticketID, text: text})
	return nil
}
