package meter

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
)

const (
	anthropicJSON = `{"content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0}}`
	anthropicSSE  = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\"output_tokens\":1,\"cache_read_input_tokens\":1000}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hi\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":20}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	chatSSE = "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1100,\"completion_tokens\":20,\"prompt_tokens_details\":{\"cached_tokens\":1000}}}\n\n" +
		"data: [DONE]\n\n"
	responsesJSON = `{"output":[],"usage":{"input_tokens":1100,"output_tokens":20,"input_tokens_details":{"cached_tokens":1000}}}`
)

type upstreamRecorder struct {
	calls    int32
	lastKey  string
	lastAuth string
	lastBody map[string]any
}

func newUpstream(t *testing.T, rec *upstreamRecorder) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&rec.calls, 1)
		rec.lastKey, rec.lastAuth = r.Header.Get("x-api-key"), r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		rec.lastBody = nil
		json.Unmarshal(b, &rec.lastBody)
		stream, _ := rec.lastBody["stream"].(bool)
		switch {
		case rec.lastBody["model"] == "fail":
			w.WriteHeader(500)
		case r.URL.Path == "/v1/messages" && stream:
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, anthropicSSE)
		case r.URL.Path == "/v1/messages":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, anthropicJSON)
		case r.URL.Path == "/v1/chat/completions" && stream:
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, chatSSE)
		case r.URL.Path == "/v1/chat/completions":
			io.WriteString(w, `{"choices":[{"message":{"content":"x"}}]}`) // no usage
		case r.URL.Path == "/v1/responses":
			io.WriteString(w, responsesJSON)
		default:
			w.WriteHeader(404)
		}
	}))
}

type proxyEnv struct {
	*env
	proxy *httptest.Server
	rec   *upstreamRecorder
	token string
}

func newProxyEnv(t *testing.T, budget int64) *proxyEnv {
	t.Helper()
	e := newEnv(t, 0, 0)
	e.ledger.Mint(context.Background(), ledger.AgentAccount("a1"), 1_000_000, "g")
	e.meter.SetBudget("att1", budget)
	rec := &upstreamRecorder{}
	up := newUpstream(t, rec)
	t.Cleanup(up.Close)
	tokens := NewTokens()
	tok, err := tokens.Issue(Grant{AgentID: "a1", AttemptID: "att1", Models: []string{"m", "fail"}})
	if err != nil {
		t.Fatal(err)
	}
	e.meter.prices.m["fail"] = CPM{Input: 1, Output: 1}
	p := NewProxy(e.meter, tokens, []Upstream{
		{Name: "anthropic", Kind: config.KindAnthropic, BaseURL: up.URL, APIKey: "real-anthropic-key"},
		{Name: "openai", Kind: config.KindOpenAI, BaseURL: up.URL + "/v1", APIKey: "real-openai-key"},
		{Name: "ollama", Kind: config.KindOpenAICompat, BaseURL: up.URL + "/v1"},
	}, up.Client())
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return &proxyEnv{env: e, proxy: srv, rec: rec, token: tok}
}

func (pe *proxyEnv) post(t *testing.T, path, body string, anthropicAuth bool) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, pe.proxy.URL+path, strings.NewReader(body))
	if anthropicAuth {
		req.Header.Set("x-api-key", pe.token)
	} else {
		req.Header.Set("Authorization", "Bearer "+pe.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (pe *proxyEnv) lastMetered(t *testing.T) *events.TokensMetered {
	t.Helper()
	tm := pe.eventsOf(t, "TokensMetered")
	if len(tm) == 0 {
		t.Fatal("no TokensMetered event")
	}
	return tm[len(tm)-1].(*events.TokensMetered)
}

func TestProxyMetersEveryDialect(t *testing.T) {
	cases := []struct {
		name, path, body string
		anthropicAuth    bool
		wantIn, wantOut  int64
		wantCacheRead    int64
		wantEstimated    bool
	}{
		{"anthropic json", "/anthropic/v1/messages", `{"model":"m","max_tokens":500,"messages":[]}`, true, 100, 20, 1000, false},
		{"anthropic stream", "/anthropic/v1/messages", `{"model":"m","max_tokens":500,"stream":true,"messages":[]}`, true, 100, 20, 1000, false},
		{"openai chat stream", "/openai/v1/chat/completions", `{"model":"m","stream":true,"messages":[]}`, false, 100, 20, 1000, false},
		{"openai responses", "/openai/v1/responses", `{"model":"m","input":"x"}`, false, 100, 20, 1000, false},
		{"compat without usage", "/compat/ollama/v1/chat/completions", `{"model":"m","max_tokens":300,"messages":[]}`, false, -1, 300, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pe := newProxyEnv(t, 1_000_000)
			resp, body := pe.post(t, c.path, c.body, c.anthropicAuth)
			if resp.StatusCode != 200 {
				t.Fatalf("status %d: %s", resp.StatusCode, body)
			}
			tm := pe.lastMetered(t)
			if (c.wantIn >= 0 && tm.InputTokens != c.wantIn) || tm.OutputTokens != c.wantOut ||
				tm.CacheReadTokens != c.wantCacheRead || tm.Estimated != c.wantEstimated {
				t.Errorf("TokensMetered = %+v", tm)
			}
			if tm.AttemptID != "att1" || tm.Account != "agent:a1" {
				t.Errorf("wrong payer: %+v", tm)
			}
			if strings.Contains(pe.rec.lastKey+pe.rec.lastAuth, pe.token) {
				t.Error("attempt token was forwarded upstream")
			}
			if c.anthropicAuth && pe.rec.lastKey != "real-anthropic-key" {
				t.Errorf("real key not swapped in: %q", pe.rec.lastKey)
			}
		})
	}
}

func TestProxyForcesStreamUsageAndInjectsCaps(t *testing.T) {
	pe := newProxyEnv(t, 1_000_000)
	pe.post(t, "/openai/v1/chat/completions", `{"model":"m","stream":true,"messages":[]}`, false)
	opts, _ := pe.rec.lastBody["stream_options"].(map[string]any)
	if opts["include_usage"] != true {
		t.Errorf("include_usage not forced: %v", pe.rec.lastBody)
	}
	if pe.rec.lastBody["max_completion_tokens"] == nil {
		t.Errorf("output cap not injected: %v", pe.rec.lastBody)
	}
	pe.post(t, "/compat/ollama/v1/chat/completions", `{"model":"m","messages":[]}`, false)
	if pe.rec.lastBody["max_tokens"] == nil {
		t.Errorf("compat cap should use max_tokens: %v", pe.rec.lastBody)
	}
}

func TestProxyRejections(t *testing.T) {
	pe := newProxyEnv(t, 10)
	cases := []struct {
		name, path, body string
		token            string
		want             int
	}{
		{"no token", "/anthropic/v1/messages", `{"model":"m","max_tokens":5}`, "none", 401},
		{"unknown endpoint", "/anthropic/v1/files", `{}`, "", 404},
		{"path traversal", "/anthropic/v1/../v1/files", `{}`, "", 404},
		{"model not granted", "/anthropic/v1/messages", `{"model":"fake-good","max_tokens":5}`, "", 403},
		{"bad json", "/anthropic/v1/messages", `not json`, "", 400},
		{"over budget", "/anthropic/v1/messages", `{"model":"m","max_tokens":5000}`, "", 400},
	}
	for _, c := range cases {
		req, _ := http.NewRequest(http.MethodPost, pe.proxy.URL+c.path, strings.NewReader(c.body))
		if c.token != "none" {
			req.Header.Set("x-api-key", pe.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: status %d, want %d", c.name, resp.StatusCode, c.want)
		}
	}
	if pe.rec.calls != 0 {
		t.Fatalf("%d rejected requests reached the upstream", pe.rec.calls)
	}
	if br := pe.eventsOf(t, "BudgetRefused"); len(br) != 1 {
		t.Fatalf("BudgetRefused events = %d", len(br))
	}
}

func TestProxyUpstreamErrorIsNotCharged(t *testing.T) {
	pe := newProxyEnv(t, 1_000_000)
	resp, _ := pe.post(t, "/anthropic/v1/messages", `{"model":"fail","max_tokens":50}`, true)
	if resp.StatusCode != 500 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if len(pe.eventsOf(t, "TokensMetered")) != 0 || pe.meter.BudgetSpent("att1") != 0 {
		t.Fatal("failed upstream call was charged")
	}
	// The reservation was released: a full-budget call still fits.
	pe.meter.SetBudget("att1", 100)
	if resp, body := pe.post(t, "/anthropic/v1/messages", `{"model":"m","max_tokens":5}`, true); resp.StatusCode != 200 {
		t.Fatalf("reservation leaked: %d %s", resp.StatusCode, body)
	}
}

func TestRevokedTokenIsRejected(t *testing.T) {
	tokens := NewTokens()
	tok, _ := tokens.Issue(Grant{AgentID: "a", AttemptID: "x"})
	if _, ok := tokens.Lookup(tok); !ok {
		t.Fatal("issued token not found")
	}
	tokens.RevokeAttempt("x")
	if _, ok := tokens.Lookup(tok); ok {
		t.Fatal("revoked token still valid")
	}
}
