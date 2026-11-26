package config

import (
	"fmt"
	"time"
)

// Economy holds the economy parameters (see docs/economy.md). Ratios are
// floats; they are converted to integer credit amounts with ledger.CeilMul.
type Economy struct {
	StartingBalance           int64            `yaml:"starting_balance" json:"starting_balance"`
	BaseRate                  int64            `yaml:"base_rate" json:"base_rate"`
	MinPriceRatio             float64          `yaml:"min_price_ratio" json:"min_price_ratio"`
	DepositRatio              float64          `yaml:"deposit_ratio" json:"deposit_ratio"`
	RentPerRound              int64            `yaml:"rent_per_round" json:"rent_per_round"`
	PenaltyMultiplier         float64          `yaml:"penalty_multiplier" json:"penalty_multiplier"`
	OverdraftLimit            int64            `yaml:"overdraft_limit" json:"overdraft_limit"`
	ReviewFeeRatio            float64          `yaml:"review_fee_ratio" json:"review_fee_ratio"`
	BugBonusRatio             float64          `yaml:"bug_bonus_ratio" json:"bug_bonus_ratio"`
	ClaimFee                  int64            `yaml:"claim_fee" json:"claim_fee"`
	EscalationRatio           float64          `yaml:"escalation_ratio" json:"escalation_ratio"`
	MaxEscalations            int              `yaml:"max_escalations" json:"max_escalations"`
	RaceMinDifficulty         int              `yaml:"race_min_difficulty" json:"race_min_difficulty"`
	GateRetries               int              `yaml:"gate_retries" json:"gate_retries"`
	ReliabilityPrior          ReliabilityPrior `yaml:"reliability_prior" json:"reliability_prior"`
	QualityLambda             float64          `yaml:"quality_lambda" json:"quality_lambda"`
	BidMaxOutputTokens        int              `yaml:"bid_max_output_tokens" json:"bid_max_output_tokens"`
	AttemptBudgetMultiplier   float64          `yaml:"attempt_budget_multiplier" json:"attempt_budget_multiplier"`
	MaxSubcontractsPerAttempt int              `yaml:"max_subcontracts_per_attempt" json:"max_subcontracts_per_attempt"`
	SubcontractTimeout        Duration         `yaml:"subcontract_timeout" json:"subcontract_timeout"`
}

// ReliabilityPrior is the Beta prior used for the success estimate.
type ReliabilityPrior struct {
	Alpha float64 `yaml:"alpha" json:"alpha"`
	Beta  float64 `yaml:"beta" json:"beta"`
}

// DefaultEconomy returns the defaults from docs/economy.md.
func DefaultEconomy() Economy {
	return Economy{
		StartingBalance:           20000,
		BaseRate:                  4000,
		MinPriceRatio:             0.10,
		DepositRatio:              0.20,
		RentPerRound:              200,
		PenaltyMultiplier:         2.0,
		OverdraftLimit:            0,
		ReviewFeeRatio:            0.10,
		BugBonusRatio:             0.25,
		ClaimFee:                  300,
		EscalationRatio:           0.20,
		MaxEscalations:            3,
		RaceMinDifficulty:         4,
		GateRetries:               2,
		ReliabilityPrior:          ReliabilityPrior{Alpha: 2, Beta: 2},
		QualityLambda:             1.0,
		BidMaxOutputTokens:        400,
		AttemptBudgetMultiplier:   1.5,
		MaxSubcontractsPerAttempt: 3,
		SubcontractTimeout:        Duration(10 * time.Minute),
	}
}

func (e Economy) validate(p *problems) {
	nonNeg := map[string]int64{
		"starting_balance": e.StartingBalance, "rent_per_round": e.RentPerRound,
		"overdraft_limit": e.OverdraftLimit, "claim_fee": e.ClaimFee,
	}
	for k, v := range nonNeg {
		if v < 0 {
			p.add("economy."+k, "must be >= 0")
		}
	}
	if e.BaseRate <= 0 {
		p.add("economy.base_rate", "must be > 0")
	}
	ratio := func(k string, v, lo, hi float64) {
		if v < lo || v > hi {
			p.add("economy."+k, "must be in [%g, %g]", lo, hi)
		}
	}
	ratio("min_price_ratio", e.MinPriceRatio, 0.01, 1)
	ratio("deposit_ratio", e.DepositRatio, 0, 1)
	ratio("penalty_multiplier", e.PenaltyMultiplier, 0, 10)
	ratio("review_fee_ratio", e.ReviewFeeRatio, 0, 1)
	ratio("bug_bonus_ratio", e.BugBonusRatio, 0, 5)
	ratio("escalation_ratio", e.EscalationRatio, 0, 5)
	ratio("quality_lambda", e.QualityLambda, 0, 100)
	ratio("attempt_budget_multiplier", e.AttemptBudgetMultiplier, 0.1, 20)
	if e.MaxEscalations < 0 || e.MaxEscalations > 20 {
		p.add("economy.max_escalations", "must be in 0..20")
	}
	if e.RaceMinDifficulty < 1 || e.RaceMinDifficulty > 6 {
		p.add("economy.race_min_difficulty", "must be in 1..6 (6 disables racing)")
	}
	if e.GateRetries < 0 || e.GateRetries > 10 {
		p.add("economy.gate_retries", "must be in 0..10")
	}
	if e.ReliabilityPrior.Alpha <= 0 || e.ReliabilityPrior.Beta <= 0 {
		p.add("economy.reliability_prior", "alpha and beta must be > 0")
	}
	if e.BidMaxOutputTokens < 50 || e.BidMaxOutputTokens > 8000 {
		p.add("economy.bid_max_output_tokens", "must be in 50..8000")
	}
	if e.MaxSubcontractsPerAttempt < 0 || e.MaxSubcontractsPerAttempt > 10 {
		p.add("economy.max_subcontracts_per_attempt", "must be in 0..10")
	}
	if e.SubcontractTimeout.Std() < time.Second {
		p.add("economy.subcontract_timeout", "must be at least 1s")
	}
}

// Evolution holds selection and breeding parameters (docs/evolution.md).
// GenerationSize is used only in Workspace mode (rolling generations).
type Evolution struct {
	Generations            int      `yaml:"generations" json:"generations"`
	MaxRoundsPerGeneration int      `yaml:"max_rounds_per_generation" json:"max_rounds_per_generation"`
	GenerationSize         int      `yaml:"generation_size" json:"generation_size"`
	EliteCount             int      `yaml:"elite_count" json:"elite_count"`
	EliminatePerGeneration int      `yaml:"eliminate_per_generation" json:"eliminate_per_generation"`
	TournamentK            int      `yaml:"tournament_k" json:"tournament_k"`
	PMutate                float64  `yaml:"p_mutate" json:"p_mutate"`
	PModelMutate           float64  `yaml:"p_model_mutate" json:"p_model_mutate"`
	PPromptMutate          float64  `yaml:"p_prompt_mutate" json:"p_prompt_mutate"`
	PPromptCrossover       float64  `yaml:"p_prompt_crossover" json:"p_prompt_crossover"`
	MaxAddendumChars       int      `yaml:"max_addendum_chars" json:"max_addendum_chars"`
	HeldoutEvery           int      `yaml:"heldout_every" json:"heldout_every"`
	MutatorModel           string   `yaml:"mutator_model" json:"mutator_model"`
	ModelPool              []string `yaml:"model_pool" json:"model_pool"`
}

// DefaultEvolution returns the defaults from docs/evolution.md.
func DefaultEvolution() Evolution {
	return Evolution{
		Generations:            3,
		MaxRoundsPerGeneration: 30,
		GenerationSize:         10,
		EliteCount:             1,
		EliminatePerGeneration: 2,
		TournamentK:            3,
		PMutate:                0.25,
		PModelMutate:           0.10,
		PPromptMutate:          0.5,
		PPromptCrossover:       0.3,
		MaxAddendumChars:       1500,
		HeldoutEvery:           1,
	}
}

func (e Evolution) validate(p *problems, popSize int) {
	if e.Generations < 1 || e.Generations > 1000 {
		p.add("evolution.generations", "must be in 1..1000")
	}
	if e.MaxRoundsPerGeneration < 1 || e.MaxRoundsPerGeneration > 10000 {
		p.add("evolution.max_rounds_per_generation", "must be in 1..10000")
	}
	if e.GenerationSize < 1 {
		p.add("evolution.generation_size", "must be >= 1")
	}
	if e.EliteCount < 0 || e.EliteCount > popSize {
		p.add("evolution.elite_count", "must be in 0..population.size")
	}
	if e.EliminatePerGeneration < 0 || e.EliteCount+e.EliminatePerGeneration > popSize {
		p.add("evolution.eliminate_per_generation", "elite_count + eliminate_per_generation must not exceed population.size")
	}
	if e.TournamentK < 1 {
		p.add("evolution.tournament_k", "must be >= 1")
	}
	for k, v := range map[string]float64{"p_mutate": e.PMutate, "p_model_mutate": e.PModelMutate,
		"p_prompt_mutate": e.PPromptMutate, "p_prompt_crossover": e.PPromptCrossover} {
		if v < 0 || v > 1 {
			p.add("evolution."+k, "must be a probability in [0, 1]")
		}
	}
	if e.MaxAddendumChars < 0 || e.MaxAddendumChars > 20000 {
		p.add("evolution.max_addendum_chars", "must be in 0..20000")
	}
	if e.HeldoutEvery < 0 {
		p.add("evolution.heldout_every", "must be >= 0 (0 disables held-out evaluation)")
	}
	if e.MutatorModel == "" {
		p.add("evolution.mutator_model", "is required")
	}
	if len(e.ModelPool) == 0 {
		p.add("evolution.model_pool", "must list at least one model")
	}
	seen := map[string]bool{}
	for _, m := range e.ModelPool {
		if seen[m] {
			p.add("evolution.model_pool", "duplicate model %q", m)
		}
		seen[m] = true
	}
}

// Population is the population section: a size plus one or more seed genomes.
type Population struct {
	Size  int          `yaml:"size" json:"size"`
	Seeds []GenomeSpec `yaml:"seeds" json:"seeds"`
}

func (pop Population) validate(p *problems, pool []string, maxAddendum int) {
	if pop.Size < 2 || pop.Size > 64 {
		p.add("population.size", "must be in 2..64")
	}
	if len(pop.Seeds) == 0 {
		p.add("population.seeds", "must contain at least one seed genome")
	}
	if len(pop.Seeds) > pop.Size {
		p.add("population.seeds", "has more seeds (%d) than population.size (%d)", len(pop.Seeds), pop.Size)
	}
	inPool := map[string]bool{}
	for _, m := range pool {
		inPool[m] = true
	}
	for i, s := range pop.Seeds {
		f := fmt.Sprintf("population.seeds[%d]", i)
		s.validate(p, f, maxAddendum)
		if s.Model != "" && !inPool[s.Model] {
			p.add(f+".model", "%q is not in evolution.model_pool", s.Model)
		}
	}
}
