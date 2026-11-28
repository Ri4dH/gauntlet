package evolution

import (
	"encoding/json"
	"math"
	"math/rand"

	"gauntlet/internal/config"
)

// traitKind is how a leaf trait mutates.
type traitKind int

const (
	kindBool traitKind = iota
	kindEnum
	kindInt
	kindFloat
)

// leaf is one leaf trait of a genome: crossover picks it from one parent and
// mutation changes it on its own. model+runtime and the prompt addendum are
// handled separately (they are inherited together / by the mutator).
type leaf struct {
	name     string
	kind     traitKind
	lo, hi   float64  // int and float ranges
	enum     []string // enum values in neighbor order
	boolPtr  func(g *Genome) *bool
	intPtr   func(g *Genome) *int
	floatPtr func(g *Genome) *float64
	strPtr   func(g *Genome) *string
}

func boolLeaf(name string, p func(g *Genome) *bool) leaf {
	return leaf{name: name, kind: kindBool, boolPtr: p}
}

func intLeaf(name string, lo, hi int, p func(g *Genome) *int) leaf {
	return leaf{name: name, kind: kindInt, lo: float64(lo), hi: float64(hi), intPtr: p}
}

func floatLeaf(name string, lo, hi float64, p func(g *Genome) *float64) leaf {
	return leaf{name: name, kind: kindFloat, lo: lo, hi: hi, floatPtr: p}
}

// leaves lists every leaf trait in a fixed order (the order matters for the
// seeded RNG, so never reorder it).
var leaves = []leaf{
	{name: "traits.planning", kind: kindEnum, enum: config.PlanningLevels, strPtr: func(g *Genome) *string { return &g.Traits.Planning }},
	boolLeaf("traits.test_first", func(g *Genome) *bool { return &g.Traits.TestFirst }),
	boolLeaf("traits.self_review", func(g *Genome) *bool { return &g.Traits.SelfReview }),
	boolLeaf("traits.context.search_first", func(g *Genome) *bool { return &g.Traits.Context.SearchFirst }),
	intLeaf("traits.context.max_file_reads", config.MinMaxFileReads, config.MaxMaxFileReads, func(g *Genome) *int { return &g.Traits.Context.MaxFileReads }),
	intLeaf("traits.context.max_read_bytes", config.MinMaxReadBytes, config.MaxMaxReadBytes, func(g *Genome) *int { return &g.Traits.Context.MaxReadBytes }),
	intLeaf("traits.max_turns", config.MinMaxTurns, config.MaxMaxTurns, func(g *Genome) *int { return &g.Traits.MaxTurns }),
	boolLeaf("traits.run_tests_before_submit", func(g *Genome) *bool { return &g.Traits.RunTestsBeforeSubmit }),
	boolLeaf("traits.revise_on_review", func(g *Genome) *bool { return &g.Traits.ReviseOnReview }),
	floatLeaf("bid_strategy.markup", config.MinMarkup, config.MaxMarkup, func(g *Genome) *float64 { return &g.BidStrategy.Markup }),
	floatLeaf("bid_strategy.min_confidence", config.MinMinConf, config.MaxMinConf, func(g *Genome) *float64 { return &g.BidStrategy.MinConfidence }),
	boolLeaf("subcontract_policy.enabled", func(g *Genome) *bool { return &g.SubcontractPolicy.Enabled }),
	floatLeaf("subcontract_policy.max_share", config.MinMaxShare, config.MaxMaxShare, func(g *Genome) *float64 { return &g.SubcontractPolicy.MaxShare }),
	boolLeaf("subcontract_policy.prefer_cheaper_models", func(g *Genome) *bool { return &g.SubcontractPolicy.PreferCheaperModels }),
}

// value returns the leaf's value as JSON (for Mutation events).
func (l leaf) value(g *Genome) json.RawMessage {
	var v any
	switch l.kind {
	case kindBool:
		v = *l.boolPtr(g)
	case kindEnum:
		v = *l.strPtr(g)
	case kindInt:
		v = *l.intPtr(g)
	case kindFloat:
		v = *l.floatPtr(g)
	}
	b, _ := json.Marshal(v)
	return b
}

// copyFrom sets the leaf on dst to its value on src.
func (l leaf) copyFrom(dst, src *Genome) {
	switch l.kind {
	case kindBool:
		*l.boolPtr(dst) = *l.boolPtr(src)
	case kindEnum:
		*l.strPtr(dst) = *l.strPtr(src)
	case kindInt:
		*l.intPtr(dst) = *l.intPtr(src)
	case kindFloat:
		*l.floatPtr(dst) = *l.floatPtr(src)
	}
}

// mutate changes the leaf (docs/evolution.md): a bool flips, an enum moves to
// a neighboring value, a number is multiplied or divided by 1 + U(0.1, 0.5)
// and clamped. It reports whether the value actually changed.
func (l leaf) mutate(g *Genome, rng *rand.Rand) bool {
	before := string(l.value(g))
	switch l.kind {
	case kindBool:
		p := l.boolPtr(g)
		*p = !*p
	case kindEnum:
		p := l.strPtr(g)
		i := 0
		for k, v := range l.enum {
			if v == *p {
				i = k
			}
		}
		switch {
		case i == 0:
			i = 1
		case i == len(l.enum)-1:
			i--
		case rng.Intn(2) == 0:
			i--
		default:
			i++
		}
		*p = l.enum[i]
	case kindInt:
		p := l.intPtr(g)
		f, up := factor(rng)
		next := float64(*p) * f
		if !up {
			next = float64(*p) / f
		}
		n := int(math.Round(next))
		if n == *p { // small values: still move by one
			if up {
				n++
			} else {
				n--
			}
		}
		*p = int(math.Max(l.lo, math.Min(l.hi, float64(n))))
	case kindFloat:
		p := l.floatPtr(g)
		f, up := factor(rng)
		next := *p * f
		if !up {
			next = *p / f
		}
		if *p == 0 && up { // multiplying zero never moves it
			next = 0.05 * f
		}
		*p = math.Max(l.lo, math.Min(l.hi, math.Round(next*1000)/1000))
	}
	return string(l.value(g)) != before
}

// factor draws 1 + U(0.1, 0.5) and whether to multiply (true) or divide.
func factor(rng *rand.Rand) (float64, bool) {
	return 1 + 0.1 + 0.4*rng.Float64(), rng.Intn(2) == 0
}
