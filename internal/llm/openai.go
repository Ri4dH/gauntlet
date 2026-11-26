package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// DefaultOpenAIBaseURL is used when an openai provider has no base_url.
const DefaultOpenAIBaseURL = "https://api.openai.com/v1"

// OpenAI is a Chat Completions client. With compat set it targets any
// OpenAI-compatible endpoint (Ollama, OpenRouter, vLLM): it then sends
// max_tokens instead of max_completion_tokens and the key is optional.
type OpenAI struct {
	name    string
	baseURL string
	apiKey  string
	compat  bool
	hc      *http.Client
	retry   retryPolicy
}

// NewOpenAI returns an OpenAI client. baseURL may be empty.
func NewOpenAI(baseURL, apiKey string, hc *http.Client) *OpenAI {
	if baseURL == "" {
		baseURL = DefaultOpenAIBaseURL
	}
	return newOpenAI("openai", baseURL, apiKey, false, hc)
}

// NewOpenAICompat returns a client for an OpenAI-compatible endpoint.
func NewOpenAICompat(name, baseURL, apiKey string, hc *http.Client) *OpenAI {
	return newOpenAI(name, baseURL, apiKey, true, hc)
}

func newOpenAI(name, baseURL, apiKey string, compat bool, hc *http.Client) *OpenAI {
	if hc == nil {
		hc = http.DefaultClient
	}
	return &OpenAI{name: name, baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, compat: compat, hc: hc, retry: defaultRetry}
}

type oaiFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Arguments   string          `json:"arguments,omitempty"`
}

type oaiTool struct {
	Type     string      `json:"type"`
	Function oaiFunction `json:"function"`
}

type oaiToolCall struct {
	ID       string      `json:"id"`
	Type     string      `json:"type"`
	Function oaiFunction `json:"function"`
}

type oaiMessage struct {
	Role       string        `json:"role"`
	Content    *string       `json:"content"`
	ToolCalls  []oaiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
}

type oaiRequest struct {
	Model               string       `json:"model"`
	Messages            []oaiMessage `json:"messages"`
	Tools               []oaiTool    `json:"tools,omitempty"`
	MaxTokens           int          `json:"max_tokens,omitempty"`
	MaxCompletionTokens int          `json:"max_completion_tokens,omitempty"`
	Temperature         *float64     `json:"temperature,omitempty"`
}

// OpenAIUsage is the usage object of Chat Completions.
type OpenAIUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
}

// ToUsage converts to the neutral Usage (cached tokens split out of input).
func (u OpenAIUsage) ToUsage() Usage {
	cached := 0
	if u.PromptTokensDetails != nil {
		cached = u.PromptTokensDetails.CachedTokens
	}
	in := u.PromptTokens - cached
	if in < 0 {
		in = 0
	}
	return Usage{Input: in, Output: u.CompletionTokens, CacheRead: cached}
}

type oaiResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message      oaiMessage `json:"message"`
		FinishReason string     `json:"finish_reason"`
	} `json:"choices"`
	Usage OpenAIUsage `json:"usage"`
}

func strPtr(s string) *string { return &s }

// Complete implements Client.
func (o *OpenAI) Complete(ctx context.Context, req Request) (Response, error) {
	if err := req.Validate(); err != nil {
		return Response{}, err
	}
	body := oaiRequest{Model: req.Model, Temperature: req.Temperature}
	if o.compat {
		body.MaxTokens = req.MaxTokens
	} else {
		body.MaxCompletionTokens = req.MaxTokens
	}
	if req.System != "" {
		body.Messages = append(body.Messages, oaiMessage{Role: "system", Content: strPtr(req.System)})
	}
	for _, t := range req.Tools {
		body.Tools = append(body.Tools, oaiTool{Type: "function", Function: oaiFunction{Name: t.Name, Description: t.Description, Parameters: t.InputSchema}})
	}
	for _, m := range req.Messages {
		msgs, err := toOpenAIMessages(m)
		if err != nil {
			return Response{}, err
		}
		body.Messages = append(body.Messages, msgs...)
	}

	headers := map[string]string{}
	if o.apiKey != "" {
		headers["Authorization"] = "Bearer " + o.apiKey
	}
	var out oaiResponse
	if err := postJSON(ctx, o.hc, o.name, o.baseURL+"/chat/completions", headers, body, &out, o.retry); err != nil {
		return Response{}, err
	}
	if len(out.Choices) == 0 {
		return Response{}, fmt.Errorf("%s: response has no choices", o.name)
	}
	ch := out.Choices[0]
	resp := Response{StopReason: ch.FinishReason, Usage: out.Usage.ToUsage(), Model: out.Model}
	if ch.Message.Content != nil && *ch.Message.Content != "" {
		resp.Content = append(resp.Content, TextBlock(*ch.Message.Content))
	}
	for _, tc := range ch.Message.ToolCalls {
		args := json.RawMessage(tc.Function.Arguments)
		if !json.Valid(args) {
			args = json.RawMessage(`{}`)
		}
		resp.Content = append(resp.Content, Block{Type: BlockToolUse, ToolUseID: tc.ID, ToolName: tc.Function.Name, Input: args})
	}
	return resp, nil
}

// toOpenAIMessages maps one neutral message to Chat Completions messages:
// tool results become separate "tool" role messages.
func toOpenAIMessages(m Message) ([]oaiMessage, error) {
	var out []oaiMessage
	var text strings.Builder
	var calls []oaiToolCall
	for _, b := range m.Content {
		switch b.Type {
		case BlockText:
			text.WriteString(b.Text)
		case BlockToolUse:
			args := string(b.Input)
			if args == "" {
				args = "{}"
			}
			calls = append(calls, oaiToolCall{ID: b.ToolUseID, Type: "function", Function: oaiFunction{Name: b.ToolName, Arguments: args}})
		case BlockToolResult:
			content := b.Text
			if b.IsError {
				content = "ERROR: " + content
			}
			out = append(out, oaiMessage{Role: "tool", ToolCallID: b.ToolUseID, Content: strPtr(content)})
		default:
			return nil, fmt.Errorf("openai: unsupported block type %q", b.Type)
		}
	}
	if text.Len() > 0 || len(calls) > 0 {
		msg := oaiMessage{Role: string(m.Role), ToolCalls: calls}
		if text.Len() > 0 {
			msg.Content = strPtr(text.String())
		}
		out = append(out, msg)
	}
	return out, nil
}
