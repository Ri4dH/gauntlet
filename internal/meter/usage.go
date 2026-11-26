package meter

import (
	"bytes"
	"encoding/json"

	"gauntlet/internal/llm"
)

// API dialects the proxy understands.
const (
	dialectAnthropic = "anthropic"
	dialectChat      = "openai-chat"
	dialectResponses = "openai-responses"
)

// responsesUsage is the usage object of the OpenAI Responses API.
type responsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

func (u responsesUsage) toUsage() llm.Usage {
	cached := 0
	if u.InputTokensDetails != nil {
		cached = u.InputTokensDetails.CachedTokens
	}
	return llm.Usage{Input: max(0, u.InputTokens-cached), Output: u.OutputTokens, CacheRead: cached}
}

// parseJSONUsage extracts usage from a non-streaming response body.
func parseJSONUsage(dialect string, body []byte) (llm.Usage, bool) {
	switch dialect {
	case dialectAnthropic:
		var r struct {
			Usage *llm.AnthropicUsage `json:"usage"`
		}
		if json.Unmarshal(body, &r) != nil || r.Usage == nil {
			return llm.Usage{}, false
		}
		return r.Usage.ToUsage(), true
	case dialectChat:
		var r struct {
			Usage *llm.OpenAIUsage `json:"usage"`
		}
		if json.Unmarshal(body, &r) != nil || r.Usage == nil {
			return llm.Usage{}, false
		}
		return r.Usage.ToUsage(), true
	case dialectResponses:
		var r struct {
			Usage *responsesUsage `json:"usage"`
		}
		if json.Unmarshal(body, &r) != nil || r.Usage == nil {
			return llm.Usage{}, false
		}
		return r.Usage.toUsage(), true
	}
	return llm.Usage{}, false
}

// sseUsage accumulates usage from server-sent events as they stream past.
type sseUsage struct {
	dialect string
	usage   llm.Usage
	found   bool
}

// line consumes one SSE line (without the trailing newline).
func (s *sseUsage) line(l []byte) {
	data, ok := bytes.CutPrefix(bytes.TrimRight(l, "\r"), []byte("data:"))
	if !ok {
		return
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return
	}
	switch s.dialect {
	case dialectAnthropic:
		s.anthropic(data)
	case dialectChat:
		var c struct {
			Usage *llm.OpenAIUsage `json:"usage"`
		}
		if json.Unmarshal(data, &c) == nil && c.Usage != nil {
			s.usage, s.found = c.Usage.ToUsage(), true
		}
	case dialectResponses:
		var e struct {
			Type     string `json:"type"`
			Response *struct {
				Usage *responsesUsage `json:"usage"`
			} `json:"response"`
		}
		if json.Unmarshal(data, &e) == nil && e.Response != nil && e.Response.Usage != nil {
			s.usage, s.found = e.Response.Usage.toUsage(), true
		}
	}
}

// anthropic handles message_start (initial usage, including cache tokens)
// and message_delta (cumulative usage; output_tokens is the final count).
func (s *sseUsage) anthropic(data []byte) {
	var e struct {
		Type    string `json:"type"`
		Message *struct {
			Usage *llm.AnthropicUsage `json:"usage"`
		} `json:"message"`
		Usage *llm.AnthropicUsage `json:"usage"`
	}
	if json.Unmarshal(data, &e) != nil {
		return
	}
	switch e.Type {
	case "message_start":
		if e.Message != nil && e.Message.Usage != nil {
			s.usage, s.found = e.Message.Usage.ToUsage(), true
		}
	case "message_delta":
		if e.Usage == nil {
			return
		}
		d := e.Usage.ToUsage()
		s.usage.Output = d.Output
		s.usage.Input = max(s.usage.Input, d.Input)
		s.usage.CacheRead = max(s.usage.CacheRead, d.CacheRead)
		s.usage.CacheWrite = max(s.usage.CacheWrite, d.CacheWrite)
		s.found = true
	}
}
