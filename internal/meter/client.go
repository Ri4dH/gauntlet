package meter

import (
	"context"

	"gauntlet/internal/llm"
)

// MeteredClient wraps an llm.Client so that every call is budget-checked
// before it is sent and charged after it returns.
type MeteredClient struct {
	m     *Meter
	inner llm.Client
	scope Scope
}

// Client returns a metered client bound to a scope.
func (m *Meter) Client(inner llm.Client, s Scope) *MeteredClient {
	return &MeteredClient{m: m, inner: inner, scope: s}
}

// Scope returns the scope this client charges.
func (c *MeteredClient) Scope() Scope { return c.scope }

// Complete implements llm.Client.
func (c *MeteredClient) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	if err := req.Validate(); err != nil {
		return llm.Response{}, err
	}
	req = withScopeMeta(req, c.scope)
	inputEst := llm.EstimateInputTokens(req)
	maxCost, err := c.m.prices.MaxCost(req.Model, inputEst, req.MaxTokens)
	if err != nil {
		return llm.Response{}, err
	}
	res, err := c.m.Reserve(ctx, c.scope, req.Model, maxCost)
	if err != nil {
		return llm.Response{}, err
	}
	resp, err := c.inner.Complete(ctx, req)
	if err != nil {
		c.m.Release(res)
		return llm.Response{}, err
	}
	usage, estimated := resp.Usage, false
	if usage.Total() == 0 {
		usage, estimated = llm.Usage{Input: inputEst, Output: req.MaxTokens}, true
	}
	// Charge even if the caller's context is cancelled: the tokens were used.
	if _, err := c.m.Settle(context.WithoutCancel(ctx), res, usage, estimated); err != nil {
		return llm.Response{}, err
	}
	return resp, nil
}

// withScopeMeta copies req.Meta and adds the scope's identity, which the fake
// provider uses to stay deterministic. The caller's map is not modified.
func withScopeMeta(req llm.Request, s Scope) llm.Request {
	meta := make(map[string]string, len(req.Meta)+3)
	for k, v := range req.Meta {
		meta[k] = v
	}
	meta[llm.MetaPurpose] = s.Purpose
	if s.AgentID != "" {
		meta[llm.MetaAgentID] = s.AgentID
	}
	if s.AttemptID != "" {
		meta[llm.MetaAttemptID] = s.AttemptID
	}
	req.Meta = meta
	return req
}
