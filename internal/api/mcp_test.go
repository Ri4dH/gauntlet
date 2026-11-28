package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gauntlet/internal/runtime"
)

const mcpToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func mcpCall(t *testing.T, h http.Handler, method, token, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	var out map[string]any
	json.Unmarshal(rr.Body.Bytes(), &out)
	return rr, out
}

func toolResult(t *testing.T, out map[string]any) (string, bool) {
	t.Helper()
	res, _ := out["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("tool result %v", out)
	}
	return content[0].(map[string]any)["text"].(string), res["isError"] == true
}

func TestMCPEndpoint(t *testing.T) {
	m := NewMCP()
	var submitted []string
	unregister := m.Register(mcpToken, runtime.AttemptTools{AttemptID: "x1",
		Ticket:       runtime.TicketView{ID: "T1", Title: "Add", Description: "Add things.", AcceptanceCriteria: []string{"it adds"}, Difficulty: 2},
		Instructions: "Budget: 10 credits.\n",
		Submit: func(s string) error {
			if len(submitted) > 0 {
				return errors.New("already submitted")
			}
			submitted = append(submitted, s)
			return nil
		}})

	// Authentication.
	for _, tok := range []string{"", "wrong", strings.Repeat("f", 64)} {
		if rr, _ := mcpCall(t, m, "POST", tok, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); rr.Code != 401 {
			t.Errorf("token %q: %d", tok, rr.Code)
		}
	}
	// The handshake.
	rr, out := mcpCall(t, m, "POST", mcpToken, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"c"}}}`)
	res, _ := out["result"].(map[string]any)
	if rr.Code != 200 || res["protocolVersion"] != "2025-03-26" || rr.Header().Get("Mcp-Session-Id") == "" || out["id"] != float64(1) {
		t.Errorf("initialize: %d %v %v", rr.Code, out, rr.Header())
	}
	if rr, _ := mcpCall(t, m, "POST", mcpToken, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); rr.Code != 202 || rr.Body.Len() != 0 {
		t.Errorf("notification: %d %q", rr.Code, rr.Body.String())
	}
	_, out = mcpCall(t, m, "POST", mcpToken, `{"jsonrpc":"2.0","id":"a","method":"tools/list"}`)
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["name"] != "ticket_info" || tools[1].(map[string]any)["name"] != "submit" {
		t.Errorf("tools without subcontract: %v", tools)
	}
	// Tools.
	_, out = mcpCall(t, m, "POST", mcpToken, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ticket_info"}}`)
	if text, isErr := toolResult(t, out); isErr || !strings.Contains(text, "Ticket T1: Add") || !strings.Contains(text, "- it adds") ||
		!strings.Contains(text, "Budget: 10") {
		t.Errorf("ticket_info: %q", text)
	}
	for body, wantErr := range map[string]bool{
		`{"name":"submit","arguments":{"summary":"done"}}`:                              false,
		`{"name":"submit","arguments":{"summary":"again"}}`:                             true,
		`{"name":"submit","arguments":{"summary":"x","extra":1}}`:                       true,
		`{"name":"subcontract","arguments":{"title":"t"}}`:                              true,
		`{"name":"rm_rf","arguments":{}}`:                                               true,
		`{"name":"submit","arguments":{"summary":"` + strings.Repeat("y", 1001) + `"}}`: true,
	} {
		_, out := mcpCall(t, m, "POST", mcpToken, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":`+body+`}`)
		if _, isErr := toolResult(t, out); isErr != wantErr {
			t.Errorf("%s: isError %v", body, isErr)
		}
	}
	if len(submitted) != 1 || submitted[0] != "done" {
		t.Errorf("submitted = %q", submitted)
	}
	// Protocol errors.
	for body, code := range map[string]float64{`{bad`: rpcParseError, `{"jsonrpc":"1.0","id":1,"method":"x"}`: rpcInvalidReq,
		`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`: rpcNoMethod, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`: rpcInvalidParam} {
		_, out := mcpCall(t, m, "POST", mcpToken, body)
		if e, _ := out["error"].(map[string]any); e == nil || e["code"] != code {
			t.Errorf("%s: %v", body, out)
		}
	}
	if rr, _ := mcpCall(t, m, "GET", mcpToken, ""); rr.Code != 405 {
		t.Errorf("GET: %d", rr.Code)
	}
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+mcpToken)
	rr = httptest.NewRecorder()
	m.ServeHTTP(rr, req)
	if rr.Code != 415 {
		t.Errorf("no Content-Type: %d", rr.Code)
	}
	// After the attempt ends the token is refused.
	unregister()
	if rr, _ := mcpCall(t, m, "POST", mcpToken, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); rr.Code != 401 {
		t.Errorf("after unregister: %d", rr.Code)
	}
}

func TestMCPSubcontractTool(t *testing.T) {
	m := NewMCP()
	var got runtime.SubcontractRequest
	m.Register(mcpToken, runtime.AttemptTools{SubcontractLimit: 500, Submit: func(string) error { return nil },
		Subcontract: func(_ context.Context, req runtime.SubcontractRequest) (runtime.SubcontractResult, error) {
			got = req
			return runtime.SubcontractResult{Accepted: true, Summary: "ok"}, nil
		}})
	_, out := mcpCall(t, m, "POST", mcpToken, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 3 || !strings.Contains(tools[2].(map[string]any)["description"].(string), "500 credits") {
		t.Errorf("tools = %v", tools)
	}
	_, out = mcpCall(t, m, "POST", mcpToken, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"subcontract","arguments":`+
		`{"title":"t","instructions":"i","files":["a.py"],"acceptance_command":"pytest","max_price":40}}}`)
	if text, isErr := toolResult(t, out); isErr || !strings.Contains(text, `"accepted":true`) || got.MaxPrice != 40 || got.Files[0] != "a.py" {
		t.Errorf("subcontract: %q %+v", text, got)
	}
}
