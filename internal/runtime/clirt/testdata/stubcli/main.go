// Command stubcli imitates the Claude Code and Codex CLIs for the clirt
// contract tests. It speaks their output formats (claude: stream-json; codex:
// exec --json JSONL), calls the model through the meter proxy with the
// attempt token, and uses the gauntlet MCP server like the real CLIs do.
//
// The dialect is the first argument (claude or codex); the scenario comes
// from STUB_SCENARIO: submit, subcontract, exit-diff, nothing, crash, budget,
// hang, netcheck.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

var dialect string

func emit(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "stubcli: "+format+"\n", args...)
	if dialect == "claude" {
		emit(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "result": fmt.Sprintf(format, args...)})
	} else {
		emit(map[string]any{"type": "turn.failed", "error": map[string]any{"message": fmt.Sprintf(format, args...)}})
	}
	os.Exit(1)
}

// flag returns the value after name in args.
func flag(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// mcpEndpoint finds the MCP server: claude reads --mcp-config, codex gets
// -c mcp_servers.gauntlet.url="..." and the token from an env var.
func mcpEndpoint(args []string) (url, token string) {
	if dialect == "claude" {
		b, err := os.ReadFile(flag(args, "--mcp-config"))
		if err != nil {
			fail("read mcp config: %v", err)
		}
		var cfg struct {
			MCPServers map[string]struct {
				Type    string            `json:"type"`
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			fail("parse mcp config: %v", err)
		}
		s := cfg.MCPServers["gauntlet"]
		return s.URL, strings.TrimPrefix(s.Headers["Authorization"], "Bearer ")
	}
	var envName string
	for i, a := range args {
		if a != "-c" || i+1 >= len(args) {
			continue
		}
		k, v, _ := strings.Cut(args[i+1], "=")
		v = strings.Trim(v, `"`)
		switch k {
		case "mcp_servers.gauntlet.url":
			url = v
		case "mcp_servers.gauntlet.bearer_token_env_var":
			envName = v
		}
	}
	return url, os.Getenv(envName)
}

type mcpClient struct {
	url, token string
	id         int
}

func (c *mcpClient) call(method string, params any) map[string]any {
	c.id++
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	req, _ := http.NewRequest("POST", c.url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fail("mcp %s: %v", method, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != 200 {
		fail("mcp %s: status %d: %v", method, resp.StatusCode, err)
	}
	if e, ok := out["error"]; ok {
		fail("mcp %s: %v", method, e)
	}
	res, _ := out["result"].(map[string]any)
	return res
}

func (c *mcpClient) tool(name string, args map[string]any) string {
	res := c.call("tools/call", map[string]any{"name": name, "arguments": args})
	content, _ := res["content"].([]any)
	text := ""
	if len(content) > 0 {
		text, _ = content[0].(map[string]any)["text"].(string)
	}
	if res["isError"] == true {
		fail("tool %s: %s", name, text)
	}
	return text
}

// codexProvider reads the custom model provider from -c overrides, as
// Codex does (it ignores OPENAI_BASE_URL).
func codexProvider(args []string) (baseURL, key string) {
	for i, a := range args {
		if a != "-c" || i+1 >= len(args) {
			continue
		}
		k, v, _ := strings.Cut(args[i+1], "=")
		v = strings.Trim(v, `"`)
		switch k {
		case "model_providers.gauntlet.base_url":
			baseURL = v
		case "model_providers.gauntlet.env_key":
			key = os.Getenv(v)
		}
	}
	return baseURL, key
}

var cliArgs []string

// model calls the model through the meter proxy, like the CLI's own client.
func model(name string, maxTokens int) (int, string) {
	var url, body string
	hdr := http.Header{"Content-Type": {"application/json"}}
	if dialect == "claude" {
		url = os.Getenv("ANTHROPIC_BASE_URL") + "/v1/messages"
		hdr.Set("x-api-key", os.Getenv("ANTHROPIC_API_KEY"))
		hdr.Set("anthropic-version", "2023-06-01")
		body = fmt.Sprintf(`{"model":%q,"max_tokens":%d,"messages":[{"role":"user","content":"hi"}]}`, name, maxTokens)
	} else {
		base, key := codexProvider(cliArgs)
		if base == "" {
			fail("no model provider configured (-c model_providers.gauntlet.base_url)")
		}
		url = base + "/chat/completions"
		hdr.Set("Authorization", "Bearer "+key)
		body = fmt.Sprintf(`{"model":%q,"max_tokens":%d,"messages":[{"role":"user","content":"hi"}]}`, name, maxTokens)
	}
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header = hdr
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fail("model call: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// tool use events, in the CLI's own format.
func useTool(name string, input map[string]any) {
	if dialect == "claude" {
		emit(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_" + name, "name": name, "input": input}}}})
		return
	}
	switch name {
	case "Bash":
		emit(map[string]any{"type": "item.started", "item": map[string]any{"id": "item_cmd", "type": "command_execution",
			"command": "bash -lc '" + input["command"].(string) + "'", "status": "in_progress"}})
	case "Edit":
		emit(map[string]any{"type": "item.completed", "item": map[string]any{"id": "item_fc", "type": "file_change",
			"changes": []any{map[string]any{"path": input["file_path"], "kind": "update"}}, "status": "completed"}})
	default: // mcp__gauntlet__<tool>
		tool := strings.TrimPrefix(name, "mcp__gauntlet__")
		emit(map[string]any{"type": "item.started", "item": map[string]any{"id": "item_mcp", "type": "mcp_tool_call",
			"server": "gauntlet", "tool": tool, "arguments": input, "status": "in_progress"}})
	}
}

func finish(text string) {
	if dialect == "claude" {
		emit(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}})
		emit(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": text, "num_turns": 4})
		return
	}
	emit(map[string]any{"type": "item.completed", "item": map[string]any{"id": "item_msg", "type": "agent_message", "text": text}})
	emit(map[string]any{"type": "turn.completed", "usage": map[string]any{"input_tokens": 10, "output_tokens": 5}})
}

func main() {
	if len(os.Args) < 2 || (os.Args[1] != "claude" && os.Args[1] != "codex") {
		fmt.Fprintln(os.Stderr, "usage: stubcli claude|codex [CLI flags]")
		os.Exit(2)
	}
	dialect = os.Args[1]
	args := os.Args[2:]
	cliArgs = args
	scenario := os.Getenv("STUB_SCENARIO")
	if dialect == "claude" {
		emit(map[string]any{"type": "system", "subtype": "init", "model": flag(args, "--model"),
			"mcp_servers": []any{map[string]any{"name": "gauntlet", "status": "connected"}}})
	} else {
		emit(map[string]any{"type": "thread.started", "thread_id": "th_1"})
		emit(map[string]any{"type": "turn.started"})
	}
	switch scenario {
	case "crash":
		fail("simulated crash")
	case "hang":
		time.Sleep(time.Hour)
	case "nothing":
		finish("Nothing to do.")
		return
	case "netcheck": // an agent container must not reach the internet
		conn, err := net.DialTimeout("tcp", "1.1.1.1:80", 3*time.Second)
		if err == nil {
			conn.Close()
			fail("reached the internet")
		}
	case "budget":
		if code, body := model(flag(args, "--model"), 1_000_000); code == 200 {
			fail("an over-budget call was forwarded: %s", body)
		}
		fail("budget exhausted")
	}

	// A model call through the meter proxy.
	if code, body := model(flag(args, "--model"), 64); code != 200 {
		fail("model call: %d %s", code, body)
	}
	if scenario == "exit-diff" {
		useTool("Edit", map[string]any{"file_path": "/work/stub.txt"})
		os.WriteFile("stub.txt", []byte("written by the stub\n"), 0o644)
		finish("Edited stub.txt.")
		return
	}
	url, token := mcpEndpoint(args)
	c := &mcpClient{url: url, token: token}
	init := c.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "stubcli", "version": "0"}})
	if init["protocolVersion"] != "2025-06-18" {
		fail("initialize: %v", init)
	}
	list := c.call("tools/list", map[string]any{})
	names := []string{}
	for _, t := range list["tools"].([]any) {
		names = append(names, t.(map[string]any)["name"].(string))
	}
	useTool("mcp__gauntlet__ticket_info", map[string]any{})
	info := c.tool("ticket_info", nil)
	useTool("Edit", map[string]any{"file_path": "/work/stub.txt"})
	if err := os.WriteFile("stub.txt", []byte("ticket: "+strings.SplitN(info, "\n", 2)[0]+"\n"), 0o644); err != nil {
		fail("write: %v", err)
	}
	useTool("Bash", map[string]any{"command": "pytest -q"})
	if scenario == "subcontract" {
		useTool("mcp__gauntlet__subcontract", map[string]any{"title": "helper"})
		out := c.tool("subcontract", map[string]any{"title": "helper", "instructions": "do it", "files": []string{"stub.txt"},
			"acceptance_command": "true", "max_price": 10})
		os.WriteFile("sub.txt", []byte(out+"\n"), 0o644)
	}
	useTool("mcp__gauntlet__submit", map[string]any{"summary": "stub done"})
	c.tool("submit", map[string]any{"summary": "stub done; tools: " + strings.Join(names, ",")})
	finish("Submitted.")
}
