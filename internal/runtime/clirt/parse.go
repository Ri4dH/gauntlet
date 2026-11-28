package clirt

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gauntlet/internal/runtime"
)

// Step is one AttemptProgress entry derived from a CLI event.
type Step struct{ Kind, Label string }

// Parser turns a CLI's event lines (stdout, one JSON object per line) into
// progress steps, and remembers the final message. Lines it does not
// understand are ignored, so new event types do not break an attempt.
type Parser interface {
	Line(line []byte) []Step
	// Result is the CLI's final message and whether the CLI reported an error.
	Result() (text string, isError bool)
}

// Parser names (gauntlet.yaml → runtimes.*.progress_parser).
const (
	ParserClaude = "claude-stream-json"
	ParserCodex  = "codex-jsonl"
)

// NewParser returns the named parser; testPatterns decide run vs test.
func NewParser(name string, testPatterns []string) (Parser, error) {
	switch name {
	case ParserClaude:
		return &claudeParser{tp: testPatterns}, nil
	case ParserCodex:
		return &codexParser{tp: testPatterns}, nil
	}
	return nil, fmt.Errorf("unknown progress parser %q (known: %s, %s)", name, ParserClaude, ParserCodex)
}

// rel shortens /work/... paths for labels.
func rel(p string) string {
	p = strings.TrimPrefix(p, "/work/")
	if p == "/work" {
		return "."
	}
	return p
}

func commandStep(cmd string, tp []string) Step {
	cmd = unwrapShell(cmd)
	if runtime.MatchesTestCommand(cmd, tp) {
		return Step{runtime.KindTest, "run " + cmd}
	}
	return Step{runtime.KindRun, "run " + cmd}
}

// shellWrapRe matches a `bash -lc '...'` style wrapper, with or without a
// path to the shell (Codex runs `/usr/bin/bash -lc "..."`).
var shellWrapRe = regexp.MustCompile(`^(?:\S*/)?(?:bash|sh|zsh)\s+-l?c\s+(.+)$`)

// unwrapShell strips a shell wrapper from a command line.
func unwrapShell(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	m := shellWrapRe.FindStringSubmatch(cmd)
	if m == nil {
		return cmd
	}
	rest := strings.TrimSpace(m[1])
	if len(rest) >= 2 && (rest[0] == '\'' || rest[0] == '"') && rest[len(rest)-1] == rest[0] {
		rest = rest[1 : len(rest)-1]
	}
	return rest
}

// mcpStep maps a call to the gauntlet MCP server.
func mcpStep(tool string, input map[string]any) Step {
	switch tool {
	case "submit":
		return Step{runtime.KindSubmit, "submit"}
	case "subcontract":
		title, _ := input["title"].(string)
		return Step{runtime.KindSubcontract, strings.TrimSpace("subcontract " + title)}
	case "ticket_info":
		return Step{runtime.KindRead, "read ticket info"}
	}
	return Step{runtime.KindThink, "tool " + tool}
}

func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// claudeParser reads `claude -p --output-format stream-json --verbose`.
// Assistant messages carry tool_use blocks; the last line is a result.
type claudeParser struct {
	tp      []string
	result  string
	isError bool
}

func (p *claudeParser) Line(line []byte) []Step {
	var ev struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		IsError bool   `json:"is_error"`
		Result  string `json:"result"`
		Message struct {
			Content []struct {
				Type  string         `json:"type"`
				Name  string         `json:"name"`
				Text  string         `json:"text"`
				Input map[string]any `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return nil
	}
	switch ev.Type {
	case "result":
		p.result, p.isError = ev.Result, ev.IsError || (ev.Subtype != "" && ev.Subtype != "success")
		return nil
	case "assistant":
	default:
		return nil
	}
	var out []Step
	for _, c := range ev.Message.Content {
		switch c.Type {
		case "text":
			if t := strings.TrimSpace(c.Text); t != "" {
				p.result = t
			}
		case "tool_use":
			out = append(out, p.tool(c.Name, c.Input))
		}
	}
	return out
}

func (p *claudeParser) tool(name string, in map[string]any) Step {
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		server, tool, _ := strings.Cut(rest, "__")
		if server == "gauntlet" {
			return mcpStep(tool, in)
		}
		return Step{runtime.KindThink, "tool " + tool}
	}
	switch name {
	case "Read", "NotebookRead":
		return Step{runtime.KindRead, "read " + rel(str(in, "file_path", "notebook_path", "path"))}
	case "LS":
		return Step{runtime.KindRead, "list " + rel(str(in, "path"))}
	case "Glob":
		return Step{runtime.KindSearch, "glob " + str(in, "pattern")}
	case "Grep":
		return Step{runtime.KindSearch, "grep " + str(in, "pattern")}
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		return Step{runtime.KindEdit, "edit " + rel(str(in, "file_path", "notebook_path", "path"))}
	case "Bash":
		return commandStep(str(in, "command"), p.tp)
	case "TodoWrite":
		todos, _ := in["todos"].([]any)
		return Step{runtime.KindPlan, fmt.Sprintf("plan: %d steps", len(todos))}
	case "WebFetch", "WebSearch":
		return Step{runtime.KindSearch, strings.ToLower(name)}
	}
	return Step{runtime.KindThink, strings.ToLower(name)}
}

func (p *claudeParser) Result() (string, bool) { return p.result, p.isError }

// codexParser reads `codex exec --json`: item events ({"type":
// "item.started"|"item.completed", "item": {...}}) and turn events, and the
// older {"msg": {"type": ...}} event shape.
type codexParser struct {
	tp      []string
	result  string
	isError bool
}

func (p *codexParser) Line(line []byte) []Step {
	var ev struct {
		Type  string         `json:"type"`
		Item  map[string]any `json:"item"`
		Error any            `json:"error"`
		Msg   map[string]any `json:"msg"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return nil
	}
	if ev.Msg != nil {
		return p.legacy(ev.Msg)
	}
	switch ev.Type {
	case "turn.failed", "error":
		p.isError = true
		return nil
	case "item.started", "item.completed":
	default:
		return nil
	}
	it := ev.Item
	kind, _ := it["type"].(string)
	started := ev.Type == "item.started"
	switch kind {
	case "command_execution":
		if started {
			return []Step{commandStep(str(it, "command"), p.tp)}
		}
	case "file_change":
		if !started {
			var out []Step
			changes, _ := it["changes"].([]any)
			for _, c := range changes {
				if m, ok := c.(map[string]any); ok {
					out = append(out, Step{runtime.KindEdit, "edit " + rel(str(m, "path"))})
				}
			}
			return out
		}
	case "mcp_tool_call":
		if started {
			args, _ := it["arguments"].(map[string]any)
			if str(it, "server") == "gauntlet" {
				return []Step{mcpStep(str(it, "tool"), args)}
			}
			return []Step{{runtime.KindThink, "tool " + str(it, "tool")}}
		}
	case "web_search":
		if started {
			return []Step{{runtime.KindSearch, "web search"}}
		}
	case "todo_list":
		if started {
			items, _ := it["items"].([]any)
			return []Step{{runtime.KindPlan, fmt.Sprintf("plan: %d steps", len(items))}}
		}
	case "agent_message":
		if !started {
			if t := strings.TrimSpace(str(it, "text")); t != "" {
				p.result = t
			}
		}
	case "error":
		p.isError = true
	}
	return nil
}

func (p *codexParser) legacy(m map[string]any) []Step {
	switch str(m, "type") {
	case "exec_command_begin":
		parts, _ := m["command"].([]any)
		words := make([]string, 0, len(parts))
		for _, w := range parts {
			if s, ok := w.(string); ok {
				words = append(words, s)
			}
		}
		cmd := strings.Join(words, " ")
		if len(words) == 3 && (words[0] == "bash" || words[0] == "sh") && strings.HasPrefix(words[1], "-") {
			cmd = words[2]
		}
		return []Step{commandStep(cmd, p.tp)}
	case "patch_apply_begin":
		changes, _ := m["changes"].(map[string]any)
		paths := make([]string, 0, len(changes))
		for path := range changes {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		out := make([]Step, len(paths))
		for i, path := range paths {
			out[i] = Step{runtime.KindEdit, "edit " + rel(path)}
		}
		return out
	case "mcp_tool_call_begin":
		inv, _ := m["invocation"].(map[string]any)
		args, _ := inv["arguments"].(map[string]any)
		if str(inv, "server") == "gauntlet" {
			return []Step{mcpStep(str(inv, "tool"), args)}
		}
	case "agent_message":
		if t := strings.TrimSpace(str(m, "message")); t != "" {
			p.result = t
		}
	case "error", "stream_error":
		p.isError = true
	}
	return nil
}

func (p *codexParser) Result() (string, bool) { return p.result, p.isError }
