package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"gauntlet/internal/runtime"
)

// MCP is the per-attempt MCP endpoint for CLI runtimes (docs/architecture.md,
// "Runtimes"): a Model Context Protocol server over streamable HTTP. It is
// served on its own listener, reachable only from the internal agent
// network. Every request must carry an attempt token as a bearer token; the
// token selects the attempt whose tools (ticket_info, subcontract, submit)
// the request sees. Responses are single JSON bodies (no server-initiated
// streams), which the streamable HTTP transport allows.
type MCP struct {
	mu       sync.RWMutex
	sessions map[[sha256.Size]byte]*mcpAttempt
}

type mcpAttempt struct {
	tools runtime.AttemptTools
}

// NewMCP returns an endpoint with no attempts registered.
func NewMCP() *MCP { return &MCP{sessions: map[[sha256.Size]byte]*mcpAttempt{}} }

// Register serves tools to requests carrying token until unregister is called.
func (m *MCP) Register(token string, tools runtime.AttemptTools) func() {
	key := sha256.Sum256([]byte(token))
	a := &mcpAttempt{tools: tools}
	m.mu.Lock()
	m.sessions[key] = a
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		if m.sessions[key] == a {
			delete(m.sessions, key)
		}
		m.mu.Unlock()
	}
}

func (m *MCP) lookup(r *http.Request) *mcpAttempt {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(tok) != 64 {
		return nil
	}
	// Keyed by the token's digest, so a lookup reveals nothing about the token.
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[sha256.Sum256([]byte(tok))]
}

const (
	mcpMaxBody      = 1 << 20
	mcpLatest       = "2025-06-18"
	rpcParseError   = -32700
	rpcInvalidReq   = -32600
	rpcNoMethod     = -32601
	rpcInvalidParam = -32602
)

var protocolRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// ServeHTTP implements http.Handler for POST /mcp.
func (m *MCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		writeError(w, http.StatusNotFound, "unknown endpoint")
		return
	}
	a := m.lookup(r)
	if a == nil {
		w.Header().Set("WWW-Authenticate", `Bearer realm="gauntlet-mcp"`)
		writeError(w, http.StatusUnauthorized, "missing or invalid attempt token")
		return
	}
	switch r.Method {
	case http.MethodPost:
	case http.MethodDelete: // the client ends its session; nothing is kept per session
		w.WriteHeader(http.StatusNoContent)
		return
	default: // GET would open a server-to-client stream, which this server does not offer
		w.Header().Set("Allow", "POST, DELETE")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, mcpMaxBody+1))
	if err != nil || len(body) > mcpMaxBody {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPC(w, rpcResponse{ID: json.RawMessage("null"), Error: &rpcError{rpcParseError, "parse error"}})
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		writeRPC(w, rpcResponse{ID: idOrNull(req.ID), Error: &rpcError{rpcInvalidReq, "invalid JSON-RPC request"}})
		return
	}
	if len(req.ID) == 0 { // a notification (notifications/initialized, cancelled): nothing to answer
		w.WriteHeader(http.StatusAccepted)
		return
	}
	result, rerr := m.dispatch(r.Context(), a, req, w)
	writeRPC(w, rpcResponse{ID: req.ID, Result: result, Error: rerr})
}

func idOrNull(id json.RawMessage) json.RawMessage {
	if len(id) == 0 {
		return json.RawMessage("null")
	}
	return id
}

func writeRPC(w http.ResponseWriter, resp rpcResponse) {
	resp.JSONRPC = "2.0"
	if resp.Error == nil && resp.Result == nil {
		resp.Result = struct{}{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

func (m *MCP) dispatch(ctx context.Context, a *mcpAttempt, req rpcRequest, w http.ResponseWriter) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := mcpLatest
		if protocolRe.MatchString(p.ProtocolVersion) {
			version = p.ProtocolVersion // only the stable core (tools) is used
		}
		var sid [16]byte
		_, _ = rand.Read(sid[:])
		w.Header().Set("Mcp-Session-Id", hex.EncodeToString(sid[:]))
		return map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "gauntlet", "version": "1"},
			"instructions":    "Gauntlet tools for this attempt: ticket_info, submit, and subcontract when allowed. Call submit when you are finished.",
		}, nil
	case "ping":
		return struct{}{}, nil
	case "tools/list":
		return map[string]any{"tools": toolList(a.tools)}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			return nil, &rpcError{rpcInvalidParam, "tools/call needs a tool name"}
		}
		text, isErr := callTool(ctx, a.tools, p.Name, p.Arguments)
		return map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": isErr}, nil
	}
	return nil, &rpcError{rpcNoMethod, "method not found: " + req.Method}
}

type mcpTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func toolList(t runtime.AttemptTools) []mcpTool {
	out := []mcpTool{
		{Name: "ticket_info", Description: "The ticket you are working on: title, description, acceptance criteria and your budget.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)},
		{Name: "submit", Description: "Finish the attempt. Gauntlet commits your changes in /work and sends them to the test gate and review.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"summary":{"type":"string","maxLength":1000}},"required":["summary"],"additionalProperties":false}`)},
	}
	if t.Subcontract != nil {
		out = append(out, mcpTool{Name: "subcontract", Description: fmt.Sprintf("Pay another agent to do a self-contained part of this ticket (at most %d credits in total). Blocks until the work is accepted or rejected.", t.SubcontractLimit),
			InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","maxLength":80},"instructions":{"type":"string","maxLength":4000},"files":{"type":"array","items":{"type":"string"}},"acceptance_command":{"type":"string","maxLength":300},"max_price":{"type":"integer","minimum":1}},"required":["title","instructions","files","acceptance_command","max_price"],"additionalProperties":false}`)})
	}
	return out
}

// callTool runs one tool; tool failures are results with isError, as MCP asks.
func callTool(ctx context.Context, t runtime.AttemptTools, name string, args json.RawMessage) (string, bool) {
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	switch name {
	case "ticket_info":
		v := t.Ticket
		var b strings.Builder
		fmt.Fprintf(&b, "Ticket %s: %s (difficulty %d/5)\n\n%s\n", v.ID, v.Title, v.Difficulty, strings.TrimSpace(v.Description))
		if len(v.AcceptanceCriteria) > 0 {
			b.WriteString("\nAcceptance criteria:\n")
			for _, c := range v.AcceptanceCriteria {
				fmt.Fprintf(&b, "- %s\n", c)
			}
		}
		b.WriteString(t.Instructions)
		return b.String(), false
	case "submit":
		var in struct {
			Summary string `json:"summary"`
		}
		if err := strictDecode(args, &in); err != nil {
			return "submit needs {summary}: " + err.Error(), true
		}
		if utf8.RuneCountInString(in.Summary) > 1000 {
			return "summary longer than 1000 characters", true
		}
		if t.Submit == nil {
			return "submit is not available", true
		}
		if err := t.Submit(in.Summary); err != nil {
			return err.Error(), true
		}
		return "Submitted. You can stop now.", false
	case "subcontract":
		if t.Subcontract == nil {
			return "subcontract is not available for this attempt", true
		}
		var in runtime.SubcontractRequest
		if err := strictDecode(args, &in); err != nil {
			return "subcontract needs {title, instructions, files, acceptance_command, max_price}: " + err.Error(), true
		}
		res, err := t.Subcontract(ctx, in)
		if err != nil {
			return "subcontract failed: " + err.Error(), true
		}
		b, _ := json.Marshal(res)
		return string(b), false
	}
	return "unknown tool " + name, true
}

func strictDecode(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
