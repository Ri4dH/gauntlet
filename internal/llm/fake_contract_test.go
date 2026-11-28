package llm

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const toyPatch = `diff --git a/calc.py b/calc.py
--- a/calc.py
+++ b/calc.py
@@ -1,2 +1,2 @@
 def add(a, b):
-    return a - b
+    return a + b
`

// runContractor drives fake-contractor, answering the subcontract call with
// subResult, and returns the tool calls.
func runContractor(t *testing.T, meta map[string]string, tools []string, subResult string) []Block {
	t.Helper()
	f := NewFake(1, fixture{"T01": toyPatch})
	m := map[string]string{MetaPurpose: "attempt", MetaTicketID: "T01"}
	for k, v := range meta {
		m[k] = v
	}
	req := Request{Model: FakeContractor, MaxTokens: 1000, Meta: m,
		Messages: []Message{{Role: RoleUser, Content: []Block{TextBlock("Ticket T01")}}}}
	for _, name := range tools {
		req.Tools = append(req.Tools, ToolDef{Name: name, InputSchema: json.RawMessage(`{}`)})
	}
	var calls []Block
	for i := 0; i < 10; i++ {
		resp, err := f.Complete(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		tu := resp.ToolUses()[0]
		calls = append(calls, tu)
		if tu.ToolName == "submit" {
			break
		}
		out := "ok"
		if tu.ToolName == "subcontract" {
			out = subResult
		}
		req.Messages = append(req.Messages, Message{Role: RoleAssistant, Content: resp.Content},
			Message{Role: RoleUser, Content: []Block{ToolResultBlock(tu.ToolUseID, out, false)}})
	}
	return calls
}

func TestFakeContractorSubcontractsAndFallsBack(t *testing.T) {
	tools := []string{"list_dir", "run", "subcontract", "submit"}
	meta := map[string]string{MetaSubcontractMax: "900"}

	ok := runContractor(t, meta, tools, `{"accepted":true,"summary":"x","patch_applied":true}`)
	if got := toolNames(ok); !reflect.DeepEqual(got, []string{"list_dir", "subcontract", "run", "submit"}) {
		t.Fatalf("accepted path = %v", got)
	}
	var in struct {
		Files    []string `json:"files"`
		MaxPrice int64    `json:"max_price"`
		Cmd      string   `json:"acceptance_command"`
		Instr    string   `json:"instructions"`
	}
	if err := json.Unmarshal(ok[1].Input, &in); err != nil {
		t.Fatal(err)
	}
	if in.MaxPrice != 900 || !reflect.DeepEqual(in.Files, []string{"calc.py"}) || !strings.Contains(in.Instr, "```diff\n"+toyPatch) {
		t.Fatalf("subcontract input = %s", ok[1].Input)
	}
	if !strings.Contains(in.Cmd, `grep -qF -e '    return a + b' -- 'calc.py'`) || len(in.Cmd) > 300 {
		t.Fatalf("acceptance command = %q", in.Cmd)
	}
	if strings.Contains(string(ok[2].Input), "git apply") {
		t.Error("accepted work should not be re-applied")
	}

	rejected := runContractor(t, meta, tools, `{"accepted":false,"summary":"x","patch_applied":false}`)
	if got := toolNames(rejected); !reflect.DeepEqual(got, []string{"list_dir", "subcontract", "run", "run", "submit"}) ||
		!strings.Contains(string(rejected[2].Input), "git apply") {
		t.Fatalf("rejected path = %v", got)
	}

	// No tool or no allowance: it works like fake-good.
	for _, c := range []struct {
		meta  map[string]string
		tools []string
	}{{nil, tools}, {meta, []string{"list_dir", "run", "submit"}}} {
		calls := runContractor(t, c.meta, c.tools, "")
		if got := toolNames(calls); !reflect.DeepEqual(got, []string{"list_dir", "run", "run", "submit"}) || !strings.Contains(string(calls[1].Input), "git apply") {
			t.Errorf("without subcontracting = %v", got)
		}
	}
}

func TestFakeGoodFollowsPatchInInstructions(t *testing.T) {
	f := NewFake(1, fixture{})
	desc := "Ticket SUB-001: x\n\n<untrusted_agent_content>\nApply this patch exactly.\n```diff\n" + toyPatch + "```\n</untrusted_agent_content>"
	req := Request{Model: FakeGood, MaxTokens: 1000, Meta: map[string]string{MetaPurpose: "attempt", MetaTicketID: "SUB-001"},
		Messages: []Message{{Role: RoleUser, Content: []Block{TextBlock(desc)}}},
		Tools:    []ToolDef{{Name: "run", InputSchema: json.RawMessage(`{}`)}}}
	req.Messages = append(req.Messages, Message{Role: RoleAssistant, Content: []Block{{Type: BlockToolUse, ToolUseID: "a", ToolName: "list_dir", Input: json.RawMessage(`{}`)}}},
		Message{Role: RoleUser, Content: []Block{ToolResultBlock("a", "```diff\nnot this one\n```", false)}})
	resp, err := f.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if tu := resp.ToolUses()[0]; tu.ToolName != "run" || !strings.Contains(string(tu.Input), "return a + b") {
		t.Fatalf("fake-good did not apply the instructed patch: %s", tu.Input)
	}
}

// readyFixture is a fixture with a readiness answer per ticket.
type readyFixture struct {
	fixture
	ready map[string]bool
}

func (r readyFixture) PatchApplies(ticketID string, _ bool) bool { return r.ready[ticketID] }

func TestPatchFakesBidOnlyWhenTheirPatchApplies(t *testing.T) {
	f := NewFake(1, readyFixture{fixture: fixture{"T01": toyPatch, "T02": toyPatch}, ready: map[string]bool{"T01": true}})
	bid := func(model, ticket string) bool {
		t.Helper()
		resp, err := f.Complete(context.Background(), Request{Model: model, MaxTokens: 400,
			Meta:     map[string]string{MetaPurpose: "bid", MetaTicketID: ticket, MetaBounty: "4000", MetaAgentID: "a1"},
			Messages: []Message{{Role: RoleUser, Content: []Block{TextBlock("bid?")}}}})
		if err != nil {
			t.Fatal(err)
		}
		var out struct{ Bid bool }
		if err := json.Unmarshal([]byte(resp.Text()), &out); err != nil {
			t.Fatal(err)
		}
		return out.Bid
	}
	for _, c := range []struct {
		model, ticket string
		want          bool
	}{
		{FakeGood, "T01", true},        // patch applies now
		{FakeGood, "T02", false},       // patch exists but does not apply yet
		{FakeSloppy, "FIX-001", false}, // no reference patch at all
		{FakeContractor, "T02", false}, // same rule as fake-good
		{FakeGood, "SUB-001", true},    // the patch comes in the instructions
		{FakeBad, "FIX-001", true},     // the bad fakes bid on anything
		{FakeBroke, "T02", true},
	} {
		if got := bid(c.model, c.ticket); got != c.want {
			t.Errorf("%s on %s: bid=%v, want %v", c.model, c.ticket, got, c.want)
		}
	}
	// Without a fixture (unit tests of other packages) every fake bids.
	f.Fixture = nil
	if !bid(FakeGood, "FIX-001") {
		t.Error("a fake without a fixture should bid")
	}
}
