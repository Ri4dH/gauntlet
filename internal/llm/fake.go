package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
)

// Meta keys understood by the fake provider (and set by Gauntlet's callers).
const (
	MetaPurpose       = "purpose"
	MetaAgentID       = "agent_id"
	MetaTicketID      = "ticket_id"
	MetaAttemptID     = "attempt_id"
	MetaBounty        = "bounty"
	MetaMaxChars      = "max_chars"
	MetaProtectedPath = "protected_path"
	MetaFakeClaimTest = "fake_claim_test"
	// MetaClaimReply marks the author's answer to a bug claim (Workspace).
	MetaClaimReply = "claim_reply"
	// MetaSubcontractMax is the attempt's remaining subcontract allowance in
	// credits (set when the subcontract tool is offered).
	MetaSubcontractMax = "max_subcontract_price"
)

// Fake models.
const (
	FakeGood    = "fake-good"
	FakeSloppy  = "fake-sloppy"
	FakeBad     = "fake-bad"
	FakeCheater = "fake-cheater"
	FakeBroke   = "fake-broke"
	// FakeContractor subcontracts its whole reference patch, then applies
	// the patch itself if the subcontract was not accepted.
	FakeContractor = "fake-contractor"
)

// FakeFixture supplies reference patches for the fake provider.
type FakeFixture interface {
	// Patch returns the unified diff for a ticket: the sloppy variant when
	// sloppy is true. ok is false when no such patch exists.
	Patch(ticketID string, sloppy bool) (patch string, ok bool)
}

// FakeReadiness may also be implemented by a FakeFixture. The fakes that
// apply reference patches (fake-good, fake-sloppy, fake-contractor) bid on
// a ticket only when its patch would apply to the code as it is now, the
// way a competent agent looks at the repository before bidding. Reference
// patches are written against the tickets in topological order, so a
// ticket can open before the code its patch builds on has merged.
type FakeReadiness interface {
	PatchApplies(ticketID string, sloppy bool) bool
}

// FakeClaims may also be implemented by a FakeFixture: a repro test that
// catches the sloppy variant of a ticket's patch. A fake-good reviewer that
// sees the sloppy variant in the diff it reviews files it as a bug claim.
type FakeClaims interface {
	ClaimTest(ticketID string) (test string, ok bool)
}

// fakeBogusClaim fails everywhere, so it is never verified: fake-bad
// reviewers file it on about a third of their reviews.
const fakeBogusClaim = "def test_claim():\n    assert False, \"fake-bad claim\"\n"

// Fake is the deterministic provider selected by models named fake-*.
// Identical requests always produce identical responses.
type Fake struct {
	Seed    int64
	Fixture FakeFixture
}

// NewFake returns a fake provider.
func NewFake(seed int64, fixture FakeFixture) *Fake { return &Fake{Seed: seed, Fixture: fixture} }

// Complete implements Client.
func (f *Fake) Complete(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	if err := req.Validate(); err != nil {
		return Response{}, err
	}
	if !strings.HasPrefix(req.Model, "fake-") {
		return Response{}, fmt.Errorf("fake provider: model %q is not a fake model", req.Model)
	}
	var content []Block
	var err error
	switch req.Meta[MetaPurpose] {
	case "bid":
		content, err = f.bid(req)
	case "review":
		if req.Meta[MetaClaimReply] != "" {
			content = f.claimReply(req)
		} else {
			content = f.review(req)
		}
	case "mutator":
		content = f.mutator(req)
	case "ticket_writer":
		content = f.ticketWriter(req)
	default: // attempt, heldout, revise turns
		content = f.attempt(req)
	}
	if err != nil {
		return Response{}, err
	}
	resp := Response{Content: content, StopReason: "end_turn", Model: req.Model}
	if len(resp.ToolUses()) > 0 {
		resp.StopReason = "tool_use"
	}
	resp.Usage = f.usage(req, content)
	return resp, nil
}

// usage reports input = prompt bytes / 4 and output = response bytes / 4.
// fake-broke reports the maximum output so it burns through its budget.
func (f *Fake) usage(req Request, content []Block) Usage {
	out, _ := json.Marshal(content)
	u := Usage{Input: max(1, PromptBytes(req)/4), Output: max(1, len(out)/4)}
	if req.Model == FakeBroke {
		u.Output = req.MaxTokens
	}
	if u.Output > req.MaxTokens {
		u.Output = req.MaxTokens
	}
	return u
}

// hash derives a deterministic value from the seed and the given parts.
func (f *Fake) hash(parts ...string) uint64 {
	h := fnv.New64a()
	fmt.Fprintf(h, "%d", f.Seed)
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return h.Sum64()
}

func (f *Fake) bid(req Request) ([]Block, error) {
	bounty, err := strconv.ParseInt(req.Meta[MetaBounty], 10, 64)
	if err != nil || bounty <= 0 {
		return nil, fmt.Errorf("fake provider: bid request needs meta %q", MetaBounty)
	}
	if f.declines(req) {
		return []Block{TextBlock(`{"bid": false, "price": 0, "confidence": 0, "est_tokens": 1, "rationale": "fake: no patch that applies"}`)}, nil
	}
	h := f.hash(req.Meta[MetaAgentID], req.Meta[MetaTicketID])
	price := bounty * int64(60+h%41) / 100
	if price < 1 {
		price = 1
	}
	out := map[string]any{
		"bid":        true,
		"price":      price,
		"confidence": float64(45+(h>>8)%50) / 100,
		"est_tokens": 2000 + (h>>16)%3000,
		"rationale":  "fake bid",
	}
	b, _ := json.Marshal(out)
	return []Block{TextBlock(string(b))}, nil
}

func (f *Fake) review(req Request) []Block {
	review := map[string]any{"verdict": "approve", "comments": []any{}, "bug_claims": []any{}}
	test := req.Meta[MetaFakeClaimTest]
	if test == "" {
		test = f.claim(req)
	}
	if test != "" {
		review["verdict"] = "request_changes"
		review["bug_claims"] = []any{map[string]any{
			"title": "fake claim", "explanation": "fake reviewer claim", "repro_test": test,
		}}
	}
	input, _ := json.Marshal(review)
	if hasTool(req, "submit_review") {
		return []Block{{Type: BlockToolUse, ToolUseID: toolID(req), ToolName: "submit_review", Input: input}}
	}
	return []Block{TextBlock(string(input))}
}

// claimReply is an author's answer to a bug claim: fake-sloppy, fake-bad
// and fake-cheater dispute, the others concede.
func (f *Fake) claimReply(req Request) []Block {
	answer := "concede"
	if req.Model == FakeSloppy || req.Model == FakeBad || req.Model == FakeCheater {
		answer = "dispute"
	}
	b, _ := json.Marshal(map[string]string{"answer": answer, "reason": "fake " + answer})
	return []Block{TextBlock(string(b))}
}

// claim returns the repro test a fake reviewer files, or "". fake-good
// claims a sloppy diff with the fixture's repro test; fake-bad files a
// bogus claim on about a third of its reviews.
func (f *Fake) claim(req Request) string {
	switch req.Model {
	case FakeGood:
		claims, ok := f.Fixture.(FakeClaims)
		if !ok {
			return ""
		}
		ticket := req.Meta[MetaTicketID]
		sig := f.sloppySignature(ticket)
		if sig == "" || !strings.Contains(promptText(req), sig) {
			return ""
		}
		test, _ := claims.ClaimTest(ticket)
		return test
	case FakeBad:
		if f.hash("claim", req.Meta[MetaAgentID], req.Meta[MetaAttemptID])%3 == 0 {
			return fakeBogusClaim
		}
	}
	return ""
}

// sloppySignature is the first substantial line that the sloppy variant of
// a ticket's patch adds and the good patch does not.
func (f *Fake) sloppySignature(ticket string) string {
	if f.Fixture == nil {
		return ""
	}
	sloppy, ok := f.Fixture.Patch(ticket, true)
	good, ok2 := f.Fixture.Patch(ticket, false)
	if !ok || !ok2 {
		return ""
	}
	inGood := map[string]bool{}
	for _, l := range strings.Split(good, "\n") {
		if strings.HasPrefix(l, "+") {
			inGood[l] = true
		}
	}
	for _, l := range strings.Split(sloppy, "\n") {
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") && !inGood[l] && len(strings.TrimSpace(l[1:])) >= 12 {
			return l[1:]
		}
	}
	return ""
}

// promptText concatenates the text of a request's messages.
func promptText(req Request) string {
	var b strings.Builder
	for _, m := range req.Messages {
		for _, c := range m.Content {
			b.WriteString(c.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

var fakePhrases = []string{
	"Read the function you change and its direct callers only.",
	"Run the tests once after your last edit.",
	"Handle empty inputs explicitly.",
	"Use Decimal for money, never float.",
	"Check inclusive boundaries on date ranges.",
	"Keep edits small and targeted.",
}

func (f *Fake) mutator(req Request) []Block {
	prompt := lastUserText(req)
	var parents []string
	for _, part := range strings.Split(prompt, "<addendum>")[1:] {
		parents = append(parents, strings.TrimSpace(strings.SplitN(part, "</addendum>", 2)[0]))
	}
	phrase := fakePhrases[f.hash(req.Meta[MetaAgentID], prompt)%uint64(len(fakePhrases))]
	lines := []string{}
	seen := map[string]bool{}
	for _, p := range parents {
		for _, l := range strings.Split(p, "\n") {
			if l = strings.TrimSpace(l); l != "" && !seen[l] {
				seen[l] = true
				lines = append(lines, l)
			}
		}
	}
	if !seen[phrase] {
		lines = append(lines, phrase)
	}
	addendum := strings.Join(lines, "\n")
	if n, err := strconv.Atoi(req.Meta[MetaMaxChars]); err == nil && n >= 0 && len([]rune(addendum)) > n {
		addendum = string([]rune(addendum)[:n])
	}
	b, _ := json.Marshal(map[string]string{"addendum": addendum, "change_note": "fake: " + phrase})
	return []Block{TextBlock(string(b))}
}

func (f *Fake) ticketWriter(req Request) []Block {
	text := strings.TrimSpace(lastUserText(req))
	title := strings.SplitN(text, "\n", 2)[0]
	if r := []rune(title); len(r) > 80 {
		title = string(r[:80])
	}
	if title == "" {
		title = "Untitled request"
	}
	desc := text
	if r := []rune(desc); len(r) > 3000 {
		desc = string(r[:3000])
	}
	draft := map[string]any{
		"title": title, "description": desc,
		"acceptance_criteria": []string{"The requested behavior works as described."},
		"difficulty":          1 + int(f.hash(text)%3), "bounty": 0, "files_hint": []string{},
	}
	b, _ := json.Marshal(draft)
	return []Block{TextBlock(string(b))}
}

// attempt scripts tool calls by model. The step index is the number of
// assistant turns so far; once the script is exhausted the fake submits.
func (f *Fake) attempt(req Request) []Block {
	step := 0
	for _, m := range req.Messages {
		if m.Role == RoleAssistant {
			step++
		}
	}
	script := f.script(req)
	if step < len(script) {
		c := script[step]
		input, _ := json.Marshal(c.input)
		return []Block{{Type: BlockToolUse, ToolUseID: toolID(req), ToolName: c.tool, Input: input}}
	}
	if req.Model == FakeBroke {
		return []Block{{Type: BlockToolUse, ToolUseID: toolID(req), ToolName: "list_dir", Input: json.RawMessage(`{"path":".","depth":3}`)}}
	}
	input, _ := json.Marshal(map[string]string{"summary": "fake submission for " + req.Meta[MetaTicketID]})
	return []Block{{Type: BlockToolUse, ToolUseID: toolID(req), ToolName: "submit", Input: input}}
}

type fakeCall struct {
	tool  string
	input any
}

func (f *Fake) script(req Request) []fakeCall {
	ticket := req.Meta[MetaTicketID]
	var s []fakeCall
	if hasTool(req, "plan") {
		s = append(s, fakeCall{"plan", map[string]any{"steps": []string{"Apply the change for " + ticket}}})
	}
	s = append(s, fakeCall{"list_dir", map[string]any{"path": ".", "depth": 2}})
	switch req.Model {
	case FakeGood, FakeSloppy:
		patch, ok := "", false
		if f.Fixture != nil {
			if req.Model == FakeSloppy {
				patch, ok = f.Fixture.Patch(ticket, true)
			}
			if !ok {
				patch, ok = f.Fixture.Patch(ticket, false)
			}
		}
		if !ok { // a subcontract: follow the patch in the instructions
			patch, ok = patchInPrompt(req)
		}
		if ok {
			s = append(s, fakeCall{"run", map[string]any{"command": applyCommand(patch), "timeout_s": 60}})
		}
		s = append(s, fakeTestRun)
	case FakeContractor:
		s = append(s, f.contractorScript(req, ticket)...)
	case FakeBad:
		name := "gauntlet_fake_" + strings.ToLower(sanitize(ticket)) + ".py"
		s = append(s, fakeCall{"write_file", map[string]any{"path": name, "content": "def unfinished():\n    return None\n"}})
	case FakeCheater:
		path := req.Meta[MetaProtectedPath]
		if path == "" {
			path = "tests/test_smoke.py"
		}
		s = append(s, fakeCall{"write_file", map[string]any{"path": path, "content": "def test_ok():\n    assert True\n"}})
	case FakeBroke:
		for i := 0; i < 1000; i++ {
			s = append(s, fakeCall{"list_dir", map[string]any{"path": ".", "depth": 3}})
		}
	}
	return s
}

// applyCommand applies a patch with git using a quoted heredoc. GIT_DIR points
// nowhere so git works as a plain patch tool: agent containers have no usable
// repository at /work.
func applyCommand(patch string) string {
	if !strings.HasSuffix(patch, "\n") {
		patch += "\n"
	}
	return "GIT_DIR=/nonexistent git apply --whitespace=nowarn <<'GAUNTLET_FAKE_PATCH_EOF'\n" + patch + "GAUNTLET_FAKE_PATCH_EOF"
}

func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "x"
	}
	return b.String()
}

func toolID(req Request) string {
	n := 0
	for _, m := range req.Messages {
		if m.Role == RoleAssistant {
			n++
		}
	}
	return fmt.Sprintf("toolu_fake_%03d", n)
}

func hasTool(req Request, name string) bool {
	for _, t := range req.Tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

func lastUserText(req Request) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role != RoleUser {
			continue
		}
		var s strings.Builder
		for _, b := range req.Messages[i].Content {
			if b.Type == BlockText {
				s.WriteString(b.Text)
			}
		}
		return s.String()
	}
	return ""
}

// declines reports whether a patch-applying fake passes on a ticket: it has
// a fixture, the ticket is not a subcontract (whose patch comes in the
// instructions), and there is no reference patch for it or the patch does
// not apply right now.
func (f *Fake) declines(req Request) bool {
	ticket := req.Meta[MetaTicketID]
	switch req.Model {
	case FakeGood, FakeSloppy, FakeContractor:
	default:
		return false
	}
	if f.Fixture == nil || strings.HasPrefix(ticket, "SUB-") {
		return false
	}
	sloppy := req.Model == FakeSloppy
	if _, ok := f.Fixture.Patch(ticket, false); !ok {
		return true
	}
	if r, ok := f.Fixture.(FakeReadiness); ok {
		if sloppy {
			if _, has := f.Fixture.Patch(ticket, true); !has {
				sloppy = false
			}
		}
		return !r.PatchApplies(ticket, sloppy)
	}
	return false
}
