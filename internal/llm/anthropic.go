package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// DefaultAnthropicBaseURL is used when a provider has no base_url.
const DefaultAnthropicBaseURL = "https://api.anthropic.com"

// AnthropicVersion is the API version header value.
const AnthropicVersion = "2023-06-01"

// Anthropic is a Messages API client. It enables prompt caching on the
// system prompt and the tool definitions, the stable prefix of every call.
type Anthropic struct {
	baseURL string
	apiKey  string
	hc      *http.Client
	retry   retryPolicy
}

// NewAnthropic returns a client. baseURL may be empty.
func NewAnthropic(baseURL, apiKey string, hc *http.Client) *Anthropic {
	if baseURL == "" {
		baseURL = DefaultAnthropicBaseURL
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Anthropic{baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, hc: hc, retry: defaultRetry}
}

type anthCache struct {
	Type string `json:"type"`
}

type anthSystem struct {
	Type         string     `json:"type"`
	Text         string     `json:"text"`
	CacheControl *anthCache `json:"cache_control,omitempty"`
}

type anthTool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"input_schema"`
	CacheControl *anthCache      `json:"cache_control,omitempty"`
}

type anthBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

type anthMessage struct {
	Role    string      `json:"role"`
	Content []anthBlock `json:"content"`
}

type anthRequest struct {
	Model       string        `json:"model"`
	MaxTokens   int           `json:"max_tokens"`
	System      []anthSystem  `json:"system,omitempty"`
	Messages    []anthMessage `json:"messages"`
	Tools       []anthTool    `json:"tools,omitempty"`
	Temperature *float64      `json:"temperature,omitempty"`
}

// AnthropicUsage is the usage object of the Messages API.
type AnthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

// ToUsage converts to the neutral Usage.
func (u AnthropicUsage) ToUsage() Usage {
	return Usage{Input: u.InputTokens, Output: u.OutputTokens, CacheRead: u.CacheReadInputTokens, CacheWrite: u.CacheCreationInputTokens}
}

type anthResponse struct {
	Model      string         `json:"model"`
	Content    []anthBlock    `json:"content"`
	StopReason string         `json:"stop_reason"`
	Usage      AnthropicUsage `json:"usage"`
}

// Complete implements Client.
func (a *Anthropic) Complete(ctx context.Context, req Request) (Response, error) {
	if err := req.Validate(); err != nil {
		return Response{}, err
	}
	body := anthRequest{Model: req.Model, MaxTokens: req.MaxTokens, Temperature: req.Temperature}
	if req.System != "" {
		body.System = []anthSystem{{Type: "text", Text: req.System, CacheControl: &anthCache{Type: "ephemeral"}}}
	}
	for i, t := range req.Tools {
		at := anthTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}
		if i == len(req.Tools)-1 {
			at.CacheControl = &anthCache{Type: "ephemeral"}
		}
		body.Tools = append(body.Tools, at)
	}
	for _, m := range req.Messages {
		am := anthMessage{Role: string(m.Role)}
		for _, b := range m.Content {
			switch b.Type {
			case BlockText:
				am.Content = append(am.Content, anthBlock{Type: "text", Text: b.Text})
			case BlockToolUse:
				in := b.Input
				if len(in) == 0 {
					in = json.RawMessage(`{}`)
				}
				am.Content = append(am.Content, anthBlock{Type: "tool_use", ID: b.ToolUseID, Name: b.ToolName, Input: in})
			case BlockToolResult:
				am.Content = append(am.Content, anthBlock{Type: "tool_result", ToolUseID: b.ToolUseID, Content: b.Text, IsError: b.IsError})
			default:
				return Response{}, fmt.Errorf("anthropic: unsupported block type %q", b.Type)
			}
		}
		body.Messages = append(body.Messages, am)
	}

	var out anthResponse
	headers := map[string]string{"x-api-key": a.apiKey, "anthropic-version": AnthropicVersion}
	if err := postJSON(ctx, a.hc, "anthropic", a.baseURL+"/v1/messages", headers, body, &out, a.retry); err != nil {
		return Response{}, err
	}
	resp := Response{StopReason: out.StopReason, Usage: out.Usage.ToUsage(), Model: out.Model}
	for _, b := range out.Content {
		switch b.Type {
		case "text":
			resp.Content = append(resp.Content, TextBlock(b.Text))
		case "tool_use":
			resp.Content = append(resp.Content, Block{Type: BlockToolUse, ToolUseID: b.ID, ToolName: b.Name, Input: b.Input})
		}
	}
	return resp, nil
}
