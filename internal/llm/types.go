// Package llm defines the provider-neutral LLM client interface and the
// provider clients: anthropic, openai, openaicompat and the deterministic
// fake provider used by every test.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// Client completes one request. Non-streaming is enough for the builtin runtime.
type Client interface {
	Complete(ctx context.Context, req Request) (Response, error)
}

// Role is a message role.
type Role string

// Roles.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// BlockType is the kind of a content block.
type BlockType string

// Block types.
const (
	BlockText       BlockType = "text"
	BlockToolUse    BlockType = "tool_use"
	BlockToolResult BlockType = "tool_result"
)

// Block is one piece of message content.
type Block struct {
	Type BlockType `json:"type"`
	// Text is the text for text blocks and the result content for tool_result.
	Text string `json:"text,omitempty"`
	// ToolUseID links tool_use and tool_result blocks.
	ToolUseID string `json:"tool_use_id,omitempty"`
	// ToolName and Input are set on tool_use blocks.
	ToolName string          `json:"tool_name,omitempty"`
	Input    json.RawMessage `json:"input,omitempty"`
	// IsError marks a failed tool_result.
	IsError bool `json:"is_error,omitempty"`
}

// TextBlock returns a text block.
func TextBlock(s string) Block { return Block{Type: BlockText, Text: s} }

// ToolResultBlock returns a tool_result block.
func ToolResultBlock(id, content string, isError bool) Block {
	return Block{Type: BlockToolResult, ToolUseID: id, Text: content, IsError: isError}
}

// Message is one conversation turn.
type Message struct {
	Role    Role    `json:"role"`
	Content []Block `json:"content"`
}

// ToolDef is a tool exposed to the model, with a JSON Schema for its input.
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// Request is a provider-neutral completion request.
type Request struct {
	Model       string
	System      string
	Messages    []Message
	Tools       []ToolDef
	MaxTokens   int
	Temperature *float64
	// Meta carries opaque hints (purpose, agent_id, ticket_id, ...). Real
	// providers ignore it; the fake provider derives its behavior from it.
	Meta map[string]string
}

// Response is a provider-neutral completion response.
type Response struct {
	Content    []Block
	StopReason string
	Usage      Usage
	Model      string
}

// Usage is token usage. Input excludes cached tokens, which are counted in
// CacheRead and CacheWrite.
type Usage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
}

// Total returns all tokens.
func (u Usage) Total() int { return u.Input + u.Output + u.CacheRead + u.CacheWrite }

// Text concatenates the text blocks of a response.
func (r Response) Text() string {
	var s string
	for _, b := range r.Content {
		if b.Type == BlockText {
			s += b.Text
		}
	}
	return s
}

// ToolUses returns the tool_use blocks of a response.
func (r Response) ToolUses() []Block {
	var out []Block
	for _, b := range r.Content {
		if b.Type == BlockToolUse {
			out = append(out, b)
		}
	}
	return out
}

// Validate checks a request before it is sent anywhere.
func (r Request) Validate() error {
	if r.Model == "" {
		return errors.New("llm request: model is required")
	}
	if r.MaxTokens <= 0 {
		return errors.New("llm request: max_tokens must be > 0")
	}
	if len(r.Messages) == 0 {
		return errors.New("llm request: at least one message is required")
	}
	for i, m := range r.Messages {
		if m.Role != RoleUser && m.Role != RoleAssistant {
			return fmt.Errorf("llm request: message %d has invalid role %q", i, m.Role)
		}
	}
	return nil
}

// PromptBytes is the size of everything sent as input: system prompt, message
// content and tool definitions. It drives input estimates and fake usage.
func PromptBytes(r Request) int {
	n := len(r.System)
	for _, m := range r.Messages {
		for _, b := range m.Content {
			n += len(b.Text) + len(b.Input) + len(b.ToolName)
		}
	}
	for _, t := range r.Tools {
		n += len(t.Name) + len(t.Description) + len(t.InputSchema)
	}
	return n
}

// EstimateInputTokens is a deliberately conservative input estimate used for
// budget checks before a call is forwarded (roughly 3 bytes per token, plus
// per-message overhead).
func EstimateInputTokens(r Request) int {
	return PromptBytes(r)/3 + 8*len(r.Messages) + 16
}

// APIError is a non-2xx response from a provider.
type APIError struct {
	Provider  string
	Status    int
	Message   string
	Retryable bool
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s API error %d: %s", e.Provider, e.Status, e.Message)
}
