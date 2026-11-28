package tests

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeOpenAI is a scripted OpenAI Responses API for running the real Codex
// CLI without a real model. Each request with tools gets the next scripted
// function call, chosen by how many function call outputs the input holds;
// the shell and MCP tool names are taken from the request's tool list.
type fakeOpenAI struct {
	mu       sync.Mutex
	requests []map[string]any
	paths    []string
}

func newFakeOpenAI(t *testing.T) (*fakeOpenAI, *httptest.Server) {
	f := &fakeOpenAI{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

// toolNames lists the function tools of a request. Tools inside a
// namespace (Codex groups MCP tools as {"type":"namespace"}) are listed as
// "<namespace>.<tool>".
func toolNames(req map[string]any) []string {
	var out []string
	tools, _ := req["tools"].([]any)
	for _, t := range tools {
		tm, _ := t.(map[string]any)
		n, _ := tm["name"].(string)
		if tm["type"] == "namespace" {
			inner, _ := tm["tools"].([]any)
			for _, it := range inner {
				if im, _ := it.(map[string]any); im != nil {
					if in, ok := im["name"].(string); ok {
						out = append(out, n+"."+in)
					}
				}
			}
			continue
		}
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

func pick(names []string, match func(string) bool) string {
	for _, n := range names {
		if match(n) {
			return n
		}
	}
	return ""
}

func (f *fakeOpenAI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.paths = append(f.paths, r.Method+" "+r.URL.Path)
	f.mu.Unlock()
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
		io.WriteString(w, `{"object":"list","data":[{"id":"gpt-test","object":"model"}],"models":[]}`)
		return
	}
	if !strings.HasSuffix(r.URL.Path, "/responses") {
		w.WriteHeader(404)
		io.WriteString(w, `{"error":{"message":"not here","type":"invalid_request_error"}}`)
		return
	}
	var req map[string]any
	json.Unmarshal(b, &req)
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	outputs := 0
	input, _ := req["input"].([]any)
	for _, it := range input {
		if im, _ := it.(map[string]any); im["type"] == "function_call_output" || im["type"] == "custom_tool_call_output" {
			outputs++
		}
	}
	names := toolNames(req)
	shell := pick(names, func(n string) bool {
		return n == "shell" || n == "exec_command" || n == "shell_command" || n == "local_shell"
	})
	info := pick(names, func(n string) bool { return strings.Contains(n, "gauntlet") && strings.Contains(n, "ticket_info") })
	submit := pick(names, func(n string) bool { return strings.Contains(n, "gauntlet") && strings.Contains(n, "submit") })
	var call map[string]any
	switch {
	case outputs == 0 && info != "":
		call = map[string]any{"name": info, "arguments": "{}"}
	case outputs == 1 && shell != "":
		cmd := "printf 'hello from the real CLI\\n' > hello.txt && (python -m pytest -q || true)"
		var args any = map[string]any{"command": []string{"bash", "-lc", cmd}}
		if shell == "exec_command" {
			args = map[string]any{"cmd": cmd}
		} else if shell == "shell_command" {
			args = map[string]any{"command": cmd}
		}
		a, _ := json.Marshal(args)
		call = map[string]any{"name": shell, "arguments": string(a)}
	case outputs == 2 && submit != "":
		call = map[string]any{"name": submit, "arguments": `{"summary":"wrote hello.txt"}`}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ev := func(data map[string]any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", data["type"], b)
	}
	resp := map[string]any{"id": "resp_fake", "object": "response", "status": "in_progress", "model": req["model"], "output": []any{}}
	ev(map[string]any{"type": "response.created", "response": resp})
	var item map[string]any
	if call != nil {
		item = map[string]any{"type": "function_call", "id": fmt.Sprintf("fc_%d", outputs), "call_id": fmt.Sprintf("call_%d", outputs),
			"name": call["name"], "arguments": call["arguments"], "status": "completed"}
		if ns, name, ok := strings.Cut(call["name"].(string), "."); ok { // a namespaced (MCP) tool
			item["namespace"], item["name"] = ns, name
		}
	} else {
		item = map[string]any{"type": "message", "id": "msg_fake", "role": "assistant", "status": "completed",
			"content": []any{map[string]any{"type": "output_text", "text": "All done.", "annotations": []any{}}}}
	}
	ev(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": item})
	ev(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item})
	done := map[string]any{"id": "resp_fake", "object": "response", "status": "completed", "model": req["model"], "output": []any{item},
		"usage": map[string]any{"input_tokens": 120, "output_tokens": 30, "total_tokens": 150,
			"input_tokens_details": map[string]any{"cached_tokens": 0}, "output_tokens_details": map[string]any{"reasoning_tokens": 0}}}
	ev(map[string]any{"type": "response.completed", "response": done})
}
