package config

// GenomeSpec is a partial genome as written in a population seed. Omitted
// fields take the genome defaults from docs/evolution.md; internal/evolution
// turns a spec into a full, immutable genome.
type GenomeSpec struct {
	Runtime           *string                `yaml:"runtime,omitempty" json:"runtime,omitempty"`
	Model             string                 `yaml:"model" json:"model"`
	Traits            *TraitsSpec            `yaml:"traits,omitempty" json:"traits,omitempty"`
	BidStrategy       *BidStrategySpec       `yaml:"bid_strategy,omitempty" json:"bid_strategy,omitempty"`
	SubcontractPolicy *SubcontractPolicySpec `yaml:"subcontract_policy,omitempty" json:"subcontract_policy,omitempty"`
	PromptAddendum    *string                `yaml:"prompt_addendum,omitempty" json:"prompt_addendum,omitempty"`
}

// TraitsSpec mirrors genome.traits with optional fields.
type TraitsSpec struct {
	Planning             *string      `yaml:"planning,omitempty" json:"planning,omitempty"`
	TestFirst            *bool        `yaml:"test_first,omitempty" json:"test_first,omitempty"`
	SelfReview           *bool        `yaml:"self_review,omitempty" json:"self_review,omitempty"`
	Context              *ContextSpec `yaml:"context,omitempty" json:"context,omitempty"`
	MaxTurns             *int         `yaml:"max_turns,omitempty" json:"max_turns,omitempty"`
	RunTestsBeforeSubmit *bool        `yaml:"run_tests_before_submit,omitempty" json:"run_tests_before_submit,omitempty"`
	ReviseOnReview       *bool        `yaml:"revise_on_review,omitempty" json:"revise_on_review,omitempty"`
}

// ContextSpec mirrors genome.traits.context.
type ContextSpec struct {
	SearchFirst  *bool `yaml:"search_first,omitempty" json:"search_first,omitempty"`
	MaxFileReads *int  `yaml:"max_file_reads,omitempty" json:"max_file_reads,omitempty"`
	MaxReadBytes *int  `yaml:"max_read_bytes,omitempty" json:"max_read_bytes,omitempty"`
}

// BidStrategySpec mirrors genome.bid_strategy.
type BidStrategySpec struct {
	Markup        *float64 `yaml:"markup,omitempty" json:"markup,omitempty"`
	MinConfidence *float64 `yaml:"min_confidence,omitempty" json:"min_confidence,omitempty"`
}

// SubcontractPolicySpec mirrors genome.subcontract_policy.
type SubcontractPolicySpec struct {
	Enabled             *bool    `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	MaxShare            *float64 `yaml:"max_share,omitempty" json:"max_share,omitempty"`
	PreferCheaperModels *bool    `yaml:"prefer_cheaper_models,omitempty" json:"prefer_cheaper_models,omitempty"`
}

// Trait ranges, shared with internal/evolution for clamping.
const (
	MinMaxFileReads = 3
	MaxMaxFileReads = 60
	MinMaxReadBytes = 2000
	MaxMaxReadBytes = 60000
	MinMaxTurns     = 8
	MaxMaxTurns     = 80
	MinMarkup       = 0.8
	MaxMarkup       = 3.0
	MinMinConf      = 0.0
	MaxMinConf      = 0.9
	MinMaxShare     = 0.0
	MaxMaxShare     = 0.8
)

// PlanningLevels are the allowed values of traits.planning, in neighbor order.
var PlanningLevels = []string{"none", "brief", "detailed"}

func (s GenomeSpec) validate(p *problems, f string, maxAddendum int) {
	if s.Model == "" {
		p.add(f+".model", "is required")
	} else if !modelIDRe.MatchString(s.Model) {
		p.add(f+".model", "invalid model id %q", s.Model)
	}
	if s.Runtime != nil && !runtimeIDs[*s.Runtime] {
		p.add(f+".runtime", "must be builtin, claude-code or codex")
	}
	if t := s.Traits; t != nil {
		if t.Planning != nil && !contains(PlanningLevels, *t.Planning) {
			p.add(f+".traits.planning", "must be none, brief or detailed")
		}
		intRange(p, f+".traits.max_turns", t.MaxTurns, MinMaxTurns, MaxMaxTurns)
		if c := t.Context; c != nil {
			intRange(p, f+".traits.context.max_file_reads", c.MaxFileReads, MinMaxFileReads, MaxMaxFileReads)
			intRange(p, f+".traits.context.max_read_bytes", c.MaxReadBytes, MinMaxReadBytes, MaxMaxReadBytes)
		}
	}
	if b := s.BidStrategy; b != nil {
		floatRange(p, f+".bid_strategy.markup", b.Markup, MinMarkup, MaxMarkup)
		floatRange(p, f+".bid_strategy.min_confidence", b.MinConfidence, MinMinConf, MaxMinConf)
	}
	if sp := s.SubcontractPolicy; sp != nil {
		floatRange(p, f+".subcontract_policy.max_share", sp.MaxShare, MinMaxShare, MaxMaxShare)
	}
	if s.PromptAddendum != nil && len([]rune(*s.PromptAddendum)) > maxAddendum {
		p.add(f+".prompt_addendum", "is longer than evolution.max_addendum_chars (%d)", maxAddendum)
	}
}

func intRange(p *problems, f string, v *int, lo, hi int) {
	if v != nil && (*v < lo || *v > hi) {
		p.add(f, "must be in %d..%d", lo, hi)
	}
}

func floatRange(p *problems, f string, v *float64, lo, hi float64) {
	if v != nil && (*v < lo || *v > hi) {
		p.add(f, "must be in [%g, %g]", lo, hi)
	}
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
