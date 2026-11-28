package tests

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// fakeAnthropic is a scripted Anthropic Messages API for running real CLIs
// (Claude Code) without a real model or an account. A request with tools
// gets the next step of the script, chosen by how many tool results the
// conversation holds; a request without tools gets a short text.
type fakeAnthropic struct {
	mu       sync.Mutex
	requests []map[string]any
	paths    []string
}

var workDirRe = regexp.MustCompile(`(?i)working directory:\s*([^\s\\"]+)`)

// step is one scripted assistant turn: a tool call, or the final text.
type step struct {
	tool  string
	input func(workDir string) map[string]any
}

var claudeScript = []step{
	{"mcp__gauntlet__ticket_info", func(string) map[string]any { return map[string]any{} }},
	{"Write", func(wd string) map[string]any {
		return map[string]any{"file_path": strings.TrimRight(wd, "/") + "/hello.txt", "content": "hello from the real CLI\n"}
	}},
	{"Bash", func(string) map[string]any {
		return map[string]any{"command": "python -m pytest -q || true", "description": "run tests"}
	}},
	{"mcp__gauntlet__submit", func(string) map[string]any { return map[string]any{"summary": "wrote hello.txt"} }},
}

func newFakeAnthropic(t *testing.T) (*fakeAnthropic, *httptest.Server) {
	f := &fakeAnthropic{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAnthropic) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.paths = append(f.paths, r.URL.Path)
	f.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/count_tokens") {
		io.WriteString(w, `{"input_tokens": 100}`)
		return
	}
	if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
		w.WriteHeader(404)
		io.WriteString(w, `{"type":"error","error":{"type":"not_found_error","message":"not here"}}`)
		return
	}
	var req map[string]any
	json.Unmarshal(b, &req)
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	model, _ := req["model"].(string)
	stream, _ := req["stream"].(bool)
	tools, _ := req["tools"].([]any)

	results := 0
	msgs, _ := req["messages"].([]any)
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		if content, ok := mm["content"].([]any); ok {
			for _, c := range content {
				if cm, _ := c.(map[string]any); cm["type"] == "tool_result" {
					results++
				}
			}
		}
	}
	wd := "/work"
	if m := workDirRe.FindStringSubmatch(string(b)); m != nil {
		wd = strings.Trim(m[1], `"\,`)
	}
	var block map[string]any
	stop := "end_turn"
	if len(tools) > 0 && results < len(claudeScript) && hasTool(tools, claudeScript[results].tool) {
		s := claudeScript[results]
		block = map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_fake_%d", results), "name": s.tool, "input": s.input(wd)}
		stop = "tool_use"
	} else {
		text := "ok"
		if len(tools) > 0 {
			text = "All done."
		}
		block = map[string]any{"type": "text", "text": text}
	}
	usage := map[string]any{"input_tokens": 120, "output_tokens": 30}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "msg_fake", "type": "message", "role": "assistant", "model": model,
			"content": []any{block}, "stop_reason": stop, "stop_sequence": nil, "usage": usage})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ev := func(name string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
	}
	ev("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_fake", "type": "message",
		"role": "assistant", "model": model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 120, "output_tokens": 1}}})
	if block["type"] == "tool_use" {
		input, _ := json.Marshal(block["input"])
		ev("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{
			"type": "tool_use", "id": block["id"], "name": block["name"], "input": map[string]any{}}})
		ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
	} else {
		ev("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": block["text"]}})
	}
	ev("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	ev("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 30}})
	ev("message_stop", map[string]any{"type": "message_stop"})
}

func hasTool(tools []any, name string) bool {
	for _, t := range tools {
		if tm, _ := t.(map[string]any); tm["name"] == name {
			return true
		}
	}
	return false
}
