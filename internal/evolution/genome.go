// Package evolution holds genomes, selection, breeding and lineage. This
// file defines the immutable Genome and how seeds become genomes.
package evolution

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"gopkg.in/yaml.v3"

	"gauntlet/internal/config"
)

// Genome is an immutable agent configuration (docs/evolution.md). Its ID is a
// content hash of everything except ID, Parents and GenerationBorn.
type Genome struct {
	ID                string            `yaml:"id" json:"id"`
	Parents           []string          `yaml:"parents" json:"parents"`
	GenerationBorn    int               `yaml:"generation_born" json:"generation_born"`
	Runtime           string            `yaml:"runtime" json:"runtime"`
	Model             string            `yaml:"model" json:"model"`
	Traits            Traits            `yaml:"traits" json:"traits"`
	BidStrategy       BidStrategy       `yaml:"bid_strategy" json:"bid_strategy"`
	SubcontractPolicy SubcontractPolicy `yaml:"subcontract_policy" json:"subcontract_policy"`
	PromptAddendum    string            `yaml:"prompt_addendum" json:"prompt_addendum"`
}

// Traits are the working-style traits.
type Traits struct {
	Planning             string  `yaml:"planning" json:"planning"`
	TestFirst            bool    `yaml:"test_first" json:"test_first"`
	SelfReview           bool    `yaml:"self_review" json:"self_review"`
	Context              Context `yaml:"context" json:"context"`
	MaxTurns             int     `yaml:"max_turns" json:"max_turns"`
	RunTestsBeforeSubmit bool    `yaml:"run_tests_before_submit" json:"run_tests_before_submit"`
	ReviseOnReview       bool    `yaml:"revise_on_review" json:"revise_on_review"`
}

// Context are the context-gathering traits.
type Context struct {
	SearchFirst  bool `yaml:"search_first" json:"search_first"`
	MaxFileReads int  `yaml:"max_file_reads" json:"max_file_reads"`
	MaxReadBytes int  `yaml:"max_read_bytes" json:"max_read_bytes"`
}

// BidStrategy is guidance inserted into the bid prompt.
type BidStrategy struct {
	Markup        float64 `yaml:"markup" json:"markup"`
	MinConfidence float64 `yaml:"min_confidence" json:"min_confidence"`
}

// SubcontractPolicy controls the subcontract tool.
type SubcontractPolicy struct {
	Enabled             bool    `yaml:"enabled" json:"enabled"`
	MaxShare            float64 `yaml:"max_share" json:"max_share"`
	PreferCheaperModels bool    `yaml:"prefer_cheaper_models" json:"prefer_cheaper_models"`
}

// DefaultGenome returns the defaults from docs/evolution.md for a model.
func DefaultGenome(model string) Genome {
	return Genome{
		Parents: []string{},
		Runtime: "builtin",
		Model:   model,
		Traits: Traits{
			Planning: "brief", SelfReview: true, MaxTurns: 30, RunTestsBeforeSubmit: true, ReviseOnReview: true,
			Context: Context{SearchFirst: true, MaxFileReads: 12, MaxReadBytes: 12000},
		},
		BidStrategy:       BidStrategy{Markup: 1.3, MinConfidence: 0.4},
		SubcontractPolicy: SubcontractPolicy{Enabled: true, MaxShare: 0.3, PreferCheaperModels: true},
		PromptAddendum:    "Prefer small, targeted edits. Read the function you change and its direct callers only.\n",
	}
}

// FromSpec builds a seed genome from a config seed, applying defaults.
func FromSpec(s config.GenomeSpec, generation int) Genome {
	g := DefaultGenome(s.Model)
	g.GenerationBorn = generation
	if s.Runtime != nil {
		g.Runtime = *s.Runtime
	}
	if t := s.Traits; t != nil {
		setStr(&g.Traits.Planning, t.Planning)
		setBool(&g.Traits.TestFirst, t.TestFirst)
		setBool(&g.Traits.SelfReview, t.SelfReview)
		setInt(&g.Traits.MaxTurns, t.MaxTurns)
		setBool(&g.Traits.RunTestsBeforeSubmit, t.RunTestsBeforeSubmit)
		setBool(&g.Traits.ReviseOnReview, t.ReviseOnReview)
		if c := t.Context; c != nil {
			setBool(&g.Traits.Context.SearchFirst, c.SearchFirst)
			setInt(&g.Traits.Context.MaxFileReads, c.MaxFileReads)
			setInt(&g.Traits.Context.MaxReadBytes, c.MaxReadBytes)
		}
	}
	if b := s.BidStrategy; b != nil {
		setFloat(&g.BidStrategy.Markup, b.Markup)
		setFloat(&g.BidStrategy.MinConfidence, b.MinConfidence)
	}
	if sp := s.SubcontractPolicy; sp != nil {
		setBool(&g.SubcontractPolicy.Enabled, sp.Enabled)
		setFloat(&g.SubcontractPolicy.MaxShare, sp.MaxShare)
		setBool(&g.SubcontractPolicy.PreferCheaperModels, sp.PreferCheaperModels)
	}
	if s.PromptAddendum != nil {
		g.PromptAddendum = *s.PromptAddendum
	}
	return g.WithID()
}

// Clamp forces every numeric trait into its range and unknown enums to the
// default (used after mutation).
func (g Genome) Clamp() Genome {
	g.Traits.MaxTurns = clampInt(g.Traits.MaxTurns, config.MinMaxTurns, config.MaxMaxTurns)
	g.Traits.Context.MaxFileReads = clampInt(g.Traits.Context.MaxFileReads, config.MinMaxFileReads, config.MaxMaxFileReads)
	g.Traits.Context.MaxReadBytes = clampInt(g.Traits.Context.MaxReadBytes, config.MinMaxReadBytes, config.MaxMaxReadBytes)
	g.BidStrategy.Markup = clampFloat(g.BidStrategy.Markup, config.MinMarkup, config.MaxMarkup)
	g.BidStrategy.MinConfidence = clampFloat(g.BidStrategy.MinConfidence, config.MinMinConf, config.MaxMinConf)
	g.SubcontractPolicy.MaxShare = clampFloat(g.SubcontractPolicy.MaxShare, config.MinMaxShare, config.MaxMaxShare)
	valid := false
	for _, p := range config.PlanningLevels {
		valid = valid || p == g.Traits.Planning
	}
	if !valid {
		g.Traits.Planning = "brief"
	}
	return g
}

// Validate checks ranges, the model pool and the addendum length.
func (g Genome) Validate(modelPool []string, maxAddendum int) error {
	if c := g.Clamp(); c.Traits != g.Traits || c.BidStrategy != g.BidStrategy || c.SubcontractPolicy != g.SubcontractPolicy {
		return fmt.Errorf("genome %s: a trait is out of range", g.ID)
	}
	switch g.Runtime {
	case "builtin", "claude-code", "codex":
	default:
		return fmt.Errorf("genome %s: unknown runtime %q", g.ID, g.Runtime)
	}
	inPool := len(modelPool) == 0
	for _, m := range modelPool {
		inPool = inPool || m == g.Model
	}
	if !inPool {
		return fmt.Errorf("genome %s: model %q is not in the model pool", g.ID, g.Model)
	}
	if len([]rune(g.PromptAddendum)) > maxAddendum {
		return fmt.Errorf("genome %s: prompt addendum longer than %d characters", g.ID, maxAddendum)
	}
	return nil
}

// hashed is the subset of a genome that determines its ID.
type hashed struct {
	Runtime           string            `yaml:"runtime"`
	Model             string            `yaml:"model"`
	Traits            Traits            `yaml:"traits"`
	BidStrategy       BidStrategy       `yaml:"bid_strategy"`
	SubcontractPolicy SubcontractPolicy `yaml:"subcontract_policy"`
	PromptAddendum    string            `yaml:"prompt_addendum"`
}

// ComputeID returns "g_" + the first 12 hex digits of the SHA-256 of the
// canonical YAML of the hashed fields.
func (g Genome) ComputeID() string {
	b, err := yaml.Marshal(hashed{g.Runtime, g.Model, g.Traits, g.BidStrategy, g.SubcontractPolicy, g.PromptAddendum})
	if err != nil {
		// Marshalling plain structs cannot fail; keep a stable fallback anyway.
		b = []byte(fmt.Sprintf("%#v", g))
	}
	sum := sha256.Sum256(b)
	return "g_" + hex.EncodeToString(sum[:])[:12]
}

// WithID returns the genome with its ID set from its content.
func (g Genome) WithID() Genome {
	if g.Parents == nil {
		g.Parents = []string{}
	}
	g.ID = g.ComputeID()
	return g
}

func setStr(dst *string, v *string) {
	if v != nil {
		*dst = *v
	}
}
func setBool(dst *bool, v *bool) {
	if v != nil {
		*dst = *v
	}
}
func setInt(dst *int, v *int) {
	if v != nil {
		*dst = *v
	}
}
func setFloat(dst *float64, v *float64) {
	if v != nil {
		*dst = *v
	}
}

func clampInt(v, lo, hi int) int           { return max(lo, min(hi, v)) }
func clampFloat(v, lo, hi float64) float64 { return max(lo, min(hi, v)) }
