package meter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"gauntlet/internal/config"
	"gauntlet/internal/llm"
)

// Upstream is one real provider endpoint behind the proxy.
type Upstream struct {
	Name    string
	Kind    string // anthropic | openai | openaicompat
	BaseURL string // anthropic: origin; openai/compat: base including /v1
	APIKey  string
}

// UpstreamsFromConfig builds upstreams from gauntlet.yaml, reading keys from
// the environment.
func UpstreamsFromConfig(g config.Global) []Upstream {
	var out []Upstream
	for _, p := range g.Providers {
		u := Upstream{Name: p.Name, Kind: p.Kind, BaseURL: strings.TrimRight(p.BaseURL, "/")}
		if p.APIKeyEnv != "" {
			u.APIKey = os.Getenv(p.APIKeyEnv)
		}
		if u.BaseURL == "" {
			switch p.Kind {
			case config.KindAnthropic:
				u.BaseURL = llm.DefaultAnthropicBaseURL
			case config.KindOpenAI:
				u.BaseURL = llm.DefaultOpenAIBaseURL
			}
		}
		out = append(out, u)
	}
	return out
}

// Proxy is the HTTP metering proxy for CLI runtimes. Containers authenticate
// with an attempt token; the proxy swaps in the real key upstream. Only the
// model endpoints are forwarded.
//
// Routes: /anthropic/v1/messages, /openai/v1/chat/completions,
// /openai/v1/responses and /compat/<provider>/v1/chat/completions.
type Proxy struct {
	meter  *Meter
	tokens *Tokens
	hc     *http.Client

	anthropic *Upstream
	openai    *Upstream
	compat    map[string]*Upstream

	// DefaultMaxTokens is injected when a request sets no output cap, so
	// the worst case stays bounded.
	DefaultMaxTokens int
	// MaxBodyBytes caps request bodies.
	MaxBodyBytes int64
	// Bind, if set, gives a call the context of its attempt (so its events
	// are recorded with the attempt's other events).
	Bind func(ctx context.Context, g Grant) context.Context
}

// NewProxy returns a proxy. The first anthropic and openai upstreams serve
// /anthropic and /openai; openaicompat upstreams serve /compat/<name>.
func NewProxy(m *Meter, t *Tokens, ups []Upstream, hc *http.Client) *Proxy {
	if hc == nil {
		hc = http.DefaultClient
	}
	p := &Proxy{meter: m, tokens: t, hc: hc, compat: map[string]*Upstream{},
		DefaultMaxTokens: 16384, MaxBodyBytes: 8 << 20}
	for i := range ups {
		u := &ups[i]
		switch u.Kind {
		case config.KindAnthropic:
			if p.anthropic == nil {
				p.anthropic = u
			}
		case config.KindOpenAI:
			if p.openai == nil {
				p.openai = u
			}
		case config.KindOpenAICompat:
			p.compat[u.Name] = u
		}
	}
	return p
}

type route struct {
	up      *Upstream
	dialect string
	url     string
	metered bool
}

func (p *Proxy) route(path string) (route, bool) {
	switch {
	case strings.HasPrefix(path, "/anthropic/") && p.anthropic != nil:
		rest := strings.TrimPrefix(path, "/anthropic")
		switch rest {
		case "/v1/messages":
			return route{p.anthropic, dialectAnthropic, p.anthropic.BaseURL + rest, true}, true
		case "/v1/messages/count_tokens":
			return route{p.anthropic, dialectAnthropic, p.anthropic.BaseURL + rest, false}, true
		}
	case strings.HasPrefix(path, "/openai/v1/") && p.openai != nil:
		return openAIRoute(p.openai, strings.TrimPrefix(path, "/openai/v1"))
	case strings.HasPrefix(path, "/compat/"):
		name, rest, _ := strings.Cut(strings.TrimPrefix(path, "/compat/"), "/")
		if up, ok := p.compat[name]; ok && strings.HasPrefix(rest, "v1/") {
			return openAIRoute(up, strings.TrimPrefix(rest, "v1"))
		}
	}
	return route{}, false
}

func openAIRoute(up *Upstream, rest string) (route, bool) {
	switch rest {
	case "/chat/completions":
		return route{up, dialectChat, up.BaseURL + rest, true}, true
	case "/responses":
		return route{up, dialectResponses, up.BaseURL + rest, true}, true
	}
	return route{}, false
}

// attemptToken extracts the token from x-api-key or a bearer header.
func attemptToken(r *http.Request) string {
	if k := r.Header.Get("x-api-key"); k != "" {
		return k
	}
	if a, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return strings.TrimSpace(a)
	}
	return ""
}

func proxyError(w http.ResponseWriter, status int, kind, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": kind, "message": "gauntlet: " + msg}})
	w.Write(b) //nolint:errcheck // best effort
}

// ServeHTTP implements http.Handler.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		proxyError(w, http.StatusMethodNotAllowed, "invalid_request_error", "only POST is supported")
		return
	}
	grant, ok := p.tokens.Lookup(attemptToken(r))
	if !ok {
		proxyError(w, http.StatusUnauthorized, "authentication_error", "invalid or expired attempt token")
		return
	}
	if p.Bind != nil {
		r = r.WithContext(p.Bind(r.Context(), grant))
	}
	rt, ok := p.route(r.URL.Path)
	if !ok {
		proxyError(w, http.StatusNotFound, "not_found_error", "endpoint not available through the meter")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, p.MaxBodyBytes+1))
	if err != nil || int64(len(body)) > p.MaxBodyBytes {
		proxyError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request body too large or unreadable")
		return
	}
	req, err := parseProxyRequest(body, rt, p.DefaultMaxTokens)
	if err != nil {
		proxyError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if !p.meter.prices.Has(req.model) || !grant.allows(req.model) {
		proxyError(w, http.StatusForbidden, "permission_error", fmt.Sprintf("model %q is not allowed for this attempt", req.model))
		return
	}

	var res *Reservation
	if rt.metered {
		inputEst := len(req.body)/3 + 16
		maxCost, err := p.meter.prices.MaxCost(req.model, inputEst, req.maxTokens)
		if err != nil {
			proxyError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		res, err = p.meter.Reserve(r.Context(), grant.Scope(), req.model, maxCost)
		if err != nil {
			var refused *RefusedError
			if errors.As(err, &refused) {
				proxyError(w, http.StatusBadRequest, "budget_exhausted", refused.Error())
			} else {
				proxyError(w, http.StatusInternalServerError, "api_error", "metering failed")
			}
			return
		}
		req.inputEst = inputEst
	}
	p.forward(w, r, rt, req, res)
}

type proxyRequest struct {
	body      []byte
	model     string
	stream    bool
	maxTokens int
	inputEst  int
}

// parseProxyRequest reads model, stream and the output cap, injecting a cap
// when none is set and forcing usage reporting on OpenAI chat streams.
func parseProxyRequest(body []byte, rt route, defaultMax int) (proxyRequest, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return proxyRequest{}, fmt.Errorf("request body is not a JSON object")
	}
	model, _ := m["model"].(string)
	if model == "" {
		return proxyRequest{}, fmt.Errorf("model is required")
	}
	stream, _ := m["stream"].(bool)
	capKeys := map[string][]string{
		dialectAnthropic: {"max_tokens"},
		dialectChat:      {"max_completion_tokens", "max_tokens"},
		dialectResponses: {"max_output_tokens"},
	}[rt.dialect]
	maxTokens := 0
	for _, k := range capKeys {
		if n, ok := m[k].(json.Number); ok {
			v, err := n.Int64()
			if err != nil || v <= 0 || v > 1_000_000 {
				return proxyRequest{}, fmt.Errorf("%s must be a positive integer", k)
			}
			maxTokens = int(v)
			break
		}
	}
	if maxTokens == 0 && rt.metered {
		key := capKeys[0]
		if rt.dialect == dialectChat && rt.up.Kind == config.KindOpenAICompat {
			key = "max_tokens"
		}
		m[key] = defaultMax
		maxTokens = defaultMax
	}
	if stream && rt.dialect == dialectChat {
		opts, _ := m["stream_options"].(map[string]any)
		if opts == nil {
			opts = map[string]any{}
		}
		opts["include_usage"] = true
		m["stream_options"] = opts
	}
	out, err := json.Marshal(m)
	if err != nil {
		return proxyRequest{}, fmt.Errorf("re-encode request: %w", err)
	}
	return proxyRequest{body: out, model: model, stream: stream, maxTokens: maxTokens}, nil
}

// forwardHeaders are the only client headers passed upstream.
var forwardHeaders = []string{"Content-Type", "Accept", "Anthropic-Version", "Anthropic-Beta", "Openai-Beta"}

// returnHeaders are the only upstream headers passed back.
var returnHeaders = []string{"Content-Type", "Request-Id", "X-Request-Id", "Anthropic-Ratelimit-Requests-Remaining"}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, rt route, req proxyRequest, res *Reservation) {
	up, err := http.NewRequestWithContext(r.Context(), http.MethodPost, rt.url, bytes.NewReader(req.body))
	if err != nil {
		p.meter.Release(res)
		proxyError(w, http.StatusInternalServerError, "api_error", "build upstream request")
		return
	}
	for _, h := range forwardHeaders {
		if v := r.Header.Get(h); v != "" {
			up.Header.Set(h, v)
		}
	}
	if up.Header.Get("Content-Type") == "" {
		up.Header.Set("Content-Type", "application/json")
	}
	if rt.up.Kind == config.KindAnthropic {
		up.Header.Set("x-api-key", rt.up.APIKey)
		if up.Header.Get("Anthropic-Version") == "" {
			up.Header.Set("Anthropic-Version", llm.AnthropicVersion)
		}
	} else if rt.up.APIKey != "" {
		up.Header.Set("Authorization", "Bearer "+rt.up.APIKey)
	}

	resp, err := p.hc.Do(up)
	if err != nil {
		p.meter.Release(res)
		proxyError(w, http.StatusBadGateway, "api_error", "upstream unreachable")
		return
	}
	defer resp.Body.Close()
	for _, h := range returnHeaders {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		p.meter.Release(res) // providers do not bill failed requests
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, io.LimitReader(resp.Body, 1<<20)) //nolint:errcheck // best effort
		return
	}

	var usage llm.Usage
	var found bool
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		usage, found = streamThrough(w, resp.Body, rt.dialect)
	} else {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		usage, found = parseJSONUsage(rt.dialect, data)
		w.WriteHeader(resp.StatusCode)
		w.Write(data) //nolint:errcheck // client may have gone away; we still charge
	}
	if res == nil {
		return
	}
	estimated := !found
	if estimated {
		usage = llm.Usage{Input: req.inputEst, Output: req.maxTokens}
	}
	// Charge even if the client disconnected: the tokens were used.
	p.meter.Settle(context.WithoutCancel(r.Context()), res, usage, estimated) //nolint:errcheck // recorded inside
}

// streamThrough copies an SSE stream to the client line by line, flushing at
// event boundaries, while collecting usage.
func streamThrough(w http.ResponseWriter, body io.Reader, dialect string) (llm.Usage, bool) {
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	acc := &sseUsage{dialect: dialect}
	br := bufio.NewReaderSize(body, 64<<10)
	clientGone := false
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			acc.line(bytes.TrimRight(line, "\n"))
			if !clientGone {
				if _, werr := w.Write(line); werr != nil {
					clientGone = true
				} else if flusher != nil && len(bytes.TrimSpace(line)) == 0 {
					flusher.Flush()
				}
			}
		}
		if err != nil {
			break
		}
	}
	if flusher != nil && !clientGone {
		flusher.Flush()
	}
	return acc.usage, acc.found
}
