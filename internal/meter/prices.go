// Package meter is the single accounting point for every LLM call: an
// in-process MeteredClient for builtin runtimes and system calls, and an HTTP
// proxy for CLI runtimes. Budgets are enforced before a call is forwarded.
package meter

import (
	"fmt"
	"sort"

	"gauntlet/internal/config"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
)

// CPM is a price in integer credits per million tokens.
type CPM struct {
	Input, Output, CacheRead, CacheWrite int64
}

// PriceTable maps models to integer prices. It is built once from config.
type PriceTable struct {
	m map[string]CPM
}

// NewPriceTable converts USD-per-million-token prices to credits.
func NewPriceTable(prices map[string]config.Price) (*PriceTable, error) {
	t := &PriceTable{m: make(map[string]CPM, len(prices))}
	for model, p := range prices {
		u := p.USDPerMTok
		if u.Input < 0 || u.Output < 0 || u.CacheRead < 0 || u.CacheWrite < 0 {
			return nil, fmt.Errorf("price for %s is negative", model)
		}
		t.m[model] = CPM{
			Input:      ledger.USDToCredits(u.Input),
			Output:     ledger.USDToCredits(u.Output),
			CacheRead:  ledger.USDToCredits(u.CacheRead),
			CacheWrite: ledger.USDToCredits(u.CacheWrite),
		}
	}
	return t, nil
}

// Has reports whether model has a price.
func (t *PriceTable) Has(model string) bool { _, ok := t.m[model]; return ok }

// Models returns the priced models, sorted.
func (t *PriceTable) Models() []string {
	out := make([]string, 0, len(t.m))
	for m := range t.m {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// Get returns the price of model.
func (t *PriceTable) Get(model string) (CPM, error) {
	p, ok := t.m[model]
	if !ok {
		return CPM{}, fmt.Errorf("model %q has no price entry", model)
	}
	return p, nil
}

// Cost returns ceil(Σ tokens × cpm / 1e6), with a minimum of 1 credit for
// any call that used tokens.
func (t *PriceTable) Cost(model string, u llm.Usage) (int64, error) {
	p, err := t.Get(model)
	if err != nil {
		return 0, err
	}
	num := int64(u.Input)*p.Input + int64(u.Output)*p.Output +
		int64(u.CacheRead)*p.CacheRead + int64(u.CacheWrite)*p.CacheWrite
	cost := ledger.CeilDiv(num, 1_000_000)
	if cost < 1 && u.Total() > 0 {
		cost = 1
	}
	return cost, nil
}

// MaxCost is the worst-case cost of a call: every input token at the most
// expensive input rate (cache writes can cost more than plain input) and the
// full output allowance.
func (t *PriceTable) MaxCost(model string, inputTokens, maxOutput int) (int64, error) {
	p, err := t.Get(model)
	if err != nil {
		return 0, err
	}
	in := max(p.Input, p.CacheWrite, p.CacheRead)
	num := int64(inputTokens)*in + int64(maxOutput)*p.Output
	cost := ledger.CeilDiv(num, 1_000_000)
	if cost < 1 {
		cost = 1
	}
	return cost, nil
}
