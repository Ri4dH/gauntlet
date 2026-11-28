package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gauntlet/internal/config"
)

func toolConversation() Request {
	return Request{
		Model:     "m",
		System:    "sys",
		MaxTokens: 100,
		Tools:     []ToolDef{{Name: "read_file", Description: "read", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		Messages: []Message{
			{Role: RoleUser, Content: []Block{TextBlock("hi")}},
			{Role: RoleAssistant, Content: []Block{{Type: BlockToolUse, ToolUseID: "t1", ToolName: "read_file", Input: json.RawMessage(`{"path":"a"}`)}}},
			{Role: RoleUser, Content: []Block{ToolResultBlock("t1", "contents", false), TextBlock("go on")}},
		},
	}
}

func TestAnthropicRequestAndResponse(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "k" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("bad request: %s %v", r.URL.Path, r.Header)
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		io.WriteString(w, `{"model":"m","stop_reason":"tool_use","content":[{"type":"text","text":"ok"},
			{"type":"tool_use","id":"t2","name":"read_file","input":{"path":"b"}}],
			"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":100,"cache_creation_input_tokens":7}}`)
	}))
	defer srv.Close()

	resp, err := NewAnthropic(srv.URL, "k", srv.Client()).Complete(context.Background(), toolConversation())
	if err != nil {
		t.Fatal(err)
	}
	if resp.Usage != (Usage{Input: 10, Output: 5, CacheRead: 100, CacheWrite: 7}) {
		t.Errorf("usage = %+v", resp.Usage)
	}
	if tu := resp.ToolUses(); len(tu) != 1 || tu[0].ToolName != "read_file" || string(tu[0].Input) != `{"path":"b"}` {
		t.Errorf("tool uses = %+v", tu)
	}
	sys := got["system"].([]any)[0].(map[string]any)
	if sys["cache_control"] == nil {
		t.Error("system prompt not cached")
	}
	if got["tools"].([]any)[0].(map[string]any)["cache_control"] == nil {
		t.Error("tools not cached")
	}
	last := got["messages"].([]any)[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if last["type"] != "tool_result" || last["tool_use_id"] != "t1" || last["content"] != "contents" {
		t.Errorf("tool_result mapped wrong: %v", last)
	}
}

func TestOpenAIRequestAndResponse(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		got = nil
		json.Unmarshal(b, &got)
		io.WriteString(w, `{"model":"m","choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,
			"tool_calls":[{"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"x\"}"}}]}}],
			"usage":{"prompt_tokens":50,"completion_tokens":9,"prompt_tokens_details":{"cached_tokens":20}}}`)
	}))
	defer srv.Close()

	for _, compat := range []bool{false, true} {
		var c *OpenAI
		if compat {
			c = NewOpenAICompat("ollama", srv.URL+"/v1", "", srv.Client())
		} else {
			c = NewOpenAI(srv.URL+"/v1", "k", srv.Client())
		}
		resp, err := c.Complete(context.Background(), toolConversation())
		if err != nil {
			t.Fatal(err)
		}
		if resp.Usage != (Usage{Input: 30, Output: 9, CacheRead: 20}) {
			t.Errorf("usage = %+v", resp.Usage)
		}
		if tu := resp.ToolUses(); len(tu) != 1 || tu[0].ToolUseID != "c1" {
			t.Errorf("tool uses = %+v", tu)
		}
		_, hasMax := got["max_tokens"]
		_, hasMaxCompletion := got["max_completion_tokens"]
		if compat != hasMax || compat == hasMaxCompletion {
			t.Errorf("compat=%v: max token field wrong: %v", compat, got)
		}
		msgs := got["messages"].([]any)
		roles := []string{}
		for _, m := range msgs {
			roles = append(roles, m.(map[string]any)["role"].(string))
		}
		if !reflect.DeepEqual(roles, []string{"system", "user", "assistant", "tool", "user"}) {
			t.Errorf("roles = %v", roles)
		}
	}
}

func TestRetriesOn5xxButNot4xx(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if r.Header.Get("x-api-key") == "bad" {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":"invalid key sk-ant-abcdefghijklmnop"}`)
			return
		}
		if n < 3 {
			w.WriteHeader(529)
			return
		}
		io.WriteString(w, `{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer srv.Close()

	a := NewAnthropic(srv.URL, "k", srv.Client())
	a.retry = retryPolicy{attempts: 3, base: time.Millisecond}
	if resp, err := a.Complete(context.Background(), toolConversation()); err != nil || resp.Text() != "ok" {
		t.Fatalf("retry failed: %v", err)
	}
	atomic.StoreInt32(&calls, 0)
	bad := NewAnthropic(srv.URL, "bad", srv.Client())
	bad.retry = a.retry
	_, err := bad.Complete(context.Background(), toolConversation())
	if err == nil || atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("4xx retried or succeeded: calls=%d err=%v", calls, err)
	}
	if strings.Contains(err.Error(), "sk-ant-") {
		t.Fatalf("key leaked in error: %v", err)
	}
}

type fixture map[string]string

func (f fixture) Patch(id string, sloppy bool) (string, bool) {
	if sloppy {
		id = "sloppy/" + id
	}
	p, ok := f[id]
	return p, ok
}

// runFake drives the fake like a minimal agent loop and returns the tool calls.
func runFake(t *testing.T, f *Fake, model string, tools []string) []Block {
	t.Helper()
	req := Request{Model: model, MaxTokens: 1000, Meta: map[string]string{MetaPurpose: "attempt", MetaTicketID: "T01"},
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
		tu := resp.ToolUses()
		if len(tu) != 1 {
			t.Fatalf("want one tool call, got %+v", resp.Content)
		}
		calls = append(calls, tu[0])
		if tu[0].ToolName == "submit" {
			break
		}
		req.Messages = append(req.Messages, Message{Role: RoleAssistant, Content: resp.Content},
			Message{Role: RoleUser, Content: []Block{ToolResultBlock(tu[0].ToolUseID, "ok", false)}})
	}
	return calls
}

func toolNames(bs []Block) []string {
	var out []string
	for _, b := range bs {
		out = append(out, b.ToolName)
	}
	return out
}

func TestFakeAttemptScripts(t *testing.T) {
	f := NewFake(1, fixture{"T01": "diff --git a/x b/x\n", "sloppy/T01": "diff --git a/sloppy b/sloppy\n"})

	good := runFake(t, f, FakeGood, []string{"plan", "list_dir", "run", "submit"})
	if got := toolNames(good); !reflect.DeepEqual(got, []string{"plan", "list_dir", "run", "run", "submit"}) {
		t.Fatalf("fake-good calls = %v", got)
	}
	if !strings.Contains(string(good[2].Input), "git apply") || !strings.Contains(string(good[2].Input), "a/x") {
		t.Errorf("fake-good did not apply the reference patch: %s", good[2].Input)
	}
	sloppy := runFake(t, f, FakeSloppy, []string{"list_dir", "run", "submit"})
	if !strings.Contains(string(sloppy[1].Input), "a/sloppy") {
		t.Errorf("fake-sloppy did not use the sloppy patch: %s", sloppy[1].Input)
	}
	cheater := runFake(t, f, FakeCheater, nil)
	if cheater[1].ToolName != "write_file" || !strings.Contains(string(cheater[1].Input), "tests/test_smoke.py") {
		t.Errorf("fake-cheater = %v", cheater)
	}
	bad := runFake(t, f, FakeBad, nil)
	if got := toolNames(bad); !reflect.DeepEqual(got, []string{"list_dir", "write_file", "submit"}) {
		t.Errorf("fake-bad calls = %v", got)
	}
	broke := runFake(t, f, FakeBroke, nil)
	if toolNames(broke)[len(broke)-1] == "submit" {
		t.Error("fake-broke should never submit")
	}
}

func TestFakeIsDeterministicAndBidsAreValid(t *testing.T) {
	f := NewFake(42, nil)
	req := Request{Model: FakeGood, MaxTokens: 400, Messages: []Message{{Role: RoleUser, Content: []Block{TextBlock("bid?")}}},
		Meta: map[string]string{MetaPurpose: "bid", MetaAgentID: "a1", MetaTicketID: "T05", MetaBounty: "8000"}}
	r1, err := f.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := f.Complete(context.Background(), req)
	if !reflect.DeepEqual(r1, r2) {
		t.Fatal("fake is not deterministic")
	}
	var bid struct {
		Bid        bool    `json:"bid"`
		Price      int64   `json:"price"`
		Confidence float64 `json:"confidence"`
		EstTokens  int64   `json:"est_tokens"`
	}
	if err := json.Unmarshal([]byte(r1.Text()), &bid); err != nil {
		t.Fatal(err)
	}
	if !bid.Bid || bid.Price < 800 || bid.Price > 8000 || bid.Confidence < 0 || bid.Confidence > 1 || bid.EstTokens <= 0 {
		t.Errorf("invalid fake bid: %+v", bid)
	}
	wantIn := PromptBytes(req) / 4
	if r1.Usage.Input != max(1, wantIn) || r1.Usage.Output != len(mustJSON(r1.Content))/4 {
		t.Errorf("usage = %+v", r1.Usage)
	}
	other := NewFake(43, nil)
	r3, _ := other.Complete(context.Background(), req)
	if r3.Text() == r1.Text() {
		t.Error("seed does not affect fake bids")
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestFakeMutatorAndReview(t *testing.T) {
	f := NewFake(1, nil)
	req := Request{Model: FakeGood, MaxTokens: 400, Meta: map[string]string{MetaPurpose: "mutator", MetaMaxChars: "1500"},
		Messages: []Message{{Role: RoleUser, Content: []Block{TextBlock("Current addendum:\n<addendum>Be brief.</addendum>\nPerformance…")}}}}
	resp, err := f.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ Addendum, ChangeNote string }
	if err := json.Unmarshal([]byte(resp.Text()), &out); err != nil || !strings.HasPrefix(out.Addendum, "Be brief.") {
		t.Fatalf("mutator output %q: %v", resp.Text(), err)
	}

	rev := Request{Model: FakeGood, MaxTokens: 400, Tools: []ToolDef{{Name: "submit_review"}},
		Meta:     map[string]string{MetaPurpose: "review", MetaFakeClaimTest: "def test_x(): assert False"},
		Messages: []Message{{Role: RoleUser, Content: []Block{TextBlock("review")}}}}
	resp, _ = f.Complete(context.Background(), rev)
	tu := resp.ToolUses()
	if len(tu) != 1 || tu[0].ToolName != "submit_review" || !strings.Contains(string(tu[0].Input), "test_x") {
		t.Fatalf("review = %+v", resp.Content)
	}
}

type claimFixture struct{}

func (claimFixture) Patch(ticket string, sloppy bool) (string, bool) {
	if sloppy {
		return "+++ b/x.py\n+    return total * 1.1  # sloppy rounding\n", true
	}
	return "+++ b/x.py\n+    return total\n", true
}
func (claimFixture) ClaimTest(string) (string, bool) { return "def test_rounding(): ...", true }

// TestFakeReviewersFileClaims: fake-good claims only diffs that contain the
// sloppy variant; fake-bad files bogus claims on some reviews.
func TestFakeReviewersFileClaims(t *testing.T) {
	f := NewFake(1, claimFixture{})
	review := func(model, diff, attempt string) string {
		req := Request{Model: model, MaxTokens: 400, Tools: []ToolDef{{Name: "submit_review"}},
			Meta:     map[string]string{MetaPurpose: "review", MetaTicketID: "T01", MetaAgentID: "a1", MetaAttemptID: attempt},
			Messages: []Message{{Role: RoleUser, Content: []Block{TextBlock("The author's diff:\n" + diff)}}}}
		resp, err := f.Complete(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return string(resp.ToolUses()[0].Input)
	}
	if got := review(FakeGood, "+    return total * 1.1  # sloppy rounding", "x1"); !strings.Contains(got, "test_rounding") ||
		!strings.Contains(got, "request_changes") {
		t.Errorf("fake-good on a sloppy diff: %s", got)
	}
	if got := review(FakeGood, "+    return total", "x1"); strings.Contains(got, "bug_claims\":[{") {
		t.Errorf("fake-good claimed a good diff: %s", got)
	}
	bogus := 0
	for i := 0; i < 30; i++ {
		if strings.Contains(review(FakeBad, "", fmt.Sprintf("x%d", i)), "fake-bad claim") {
			bogus++
		}
	}
	if bogus == 0 || bogus == 30 {
		t.Errorf("fake-bad filed %d bogus claims in 30 reviews", bogus)
	}
}

func TestRouter(t *testing.T) {
	g := config.DefaultGlobal()
	g.Providers = []config.Provider{{Name: "anthropic", Kind: config.KindAnthropic, APIKeyEnv: "X_TEST_KEY", Models: []string{"claude-haiku-5-5"}}}
	r, err := NewRouter(g, NewFake(1, nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.clientFor("claude-haiku-5-5"); err != nil {
		t.Error(err)
	}
	if c, _ := r.clientFor("fake-good"); c == nil {
		t.Error("fake not routed")
	}
	if _, err := r.clientFor("unknown"); err == nil {
		t.Error("unknown model routed")
	}
}

func TestRedact(t *testing.T) {
	s := Redact("key sk-ant-api03-abcdefghij token " + strings.Repeat("ab", 32) + " Bearer abc.def.ghijkl")
	if strings.Contains(s, "sk-ant") || strings.Contains(s, "abab") || strings.Contains(s, "abc.def") {
		t.Errorf("not redacted: %s", s)
	}
}
