package llm

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"

	"gauntlet/internal/config"
)

// Router is a Client that dispatches each request to the provider serving
// its model. fake-* models always go to the fake provider.
type Router struct {
	byModel map[string]Client
	fake    Client
}

// NewRouter builds provider clients from gauntlet.yaml. Keys are read from
// the environment variables named in api_key_env. fake may be nil, in which
// case fake-* models are rejected.
func NewRouter(g config.Global, fake Client, hc *http.Client) (*Router, error) {
	r := &Router{byModel: map[string]Client{}, fake: fake}
	for _, p := range g.Providers {
		key := ""
		if p.APIKeyEnv != "" {
			key = os.Getenv(p.APIKeyEnv)
		}
		var c Client
		switch p.Kind {
		case config.KindAnthropic:
			c = NewAnthropic(p.BaseURL, key, hc)
		case config.KindOpenAI:
			c = NewOpenAI(p.BaseURL, key, hc)
		case config.KindOpenAICompat:
			c = NewOpenAICompat(p.Name, p.BaseURL, key, hc)
		default:
			return nil, fmt.Errorf("provider %s: unsupported kind %q", p.Name, p.Kind)
		}
		for _, m := range p.Models {
			r.byModel[m] = c
		}
	}
	return r, nil
}

// Complete implements Client.
func (r *Router) Complete(ctx context.Context, req Request) (Response, error) {
	c, err := r.clientFor(req.Model)
	if err != nil {
		return Response{}, err
	}
	return c.Complete(ctx, req)
}

func (r *Router) clientFor(model string) (Client, error) {
	if strings.HasPrefix(model, config.FakeModelPrefix) {
		if r.fake == nil {
			return nil, fmt.Errorf("model %q needs the fake provider, which is not enabled", model)
		}
		return r.fake, nil
	}
	if c, ok := r.byModel[model]; ok {
		return c, nil
	}
	return nil, fmt.Errorf("no provider serves model %q", model)
}
