package evolution

import (
	"fmt"
	"math/rand"
	"sort"
)

// Score is an agent's result for one generation, used for ranking.
type Score struct {
	AgentID     string
	Fitness     int64
	EscapedBugs int
	Tokens      int64
}

// Rank sorts scores best first: higher fitness, then fewer escaped bugs,
// then fewer total tokens, then lower agent ID (docs/economy.md).
func Rank(scores []Score) []Score {
	out := append([]Score(nil), scores...)
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Fitness != b.Fitness {
			return a.Fitness > b.Fitness
		}
		if a.EscapedBugs != b.EscapedBugs {
			return a.EscapedBugs < b.EscapedBugs
		}
		if a.Tokens != b.Tokens {
			return a.Tokens < b.Tokens
		}
		return a.AgentID < b.AgentID
	})
	return out
}

// Selection is the end-of-generation outcome for the living agents.
type Selection struct {
	Ranked     []Score // every living agent, best first
	Elites     []string
	Eliminated []Score // bottom-ranked agents, worst last
	Survivors  []string
}

// Select keeps the elite_count best agents, then eliminates the bottom
// eliminate count of the remaining ones (docs/evolution.md, "Selection").
func Select(scores []Score, elite, eliminate int) Selection {
	ranked := Rank(scores)
	s := Selection{Ranked: ranked}
	elite = min(elite, len(ranked))
	for _, r := range ranked[:elite] {
		s.Elites = append(s.Elites, r.AgentID)
	}
	rest := ranked[elite:]
	cut := max(0, len(rest)-eliminate)
	for _, r := range rest[:cut] {
		s.Survivors = append(s.Survivors, r.AgentID)
	}
	s.Survivors = append(append([]string(nil), s.Elites...), s.Survivors...)
	s.Eliminated = append(s.Eliminated, rest[cut:]...)
	return s
}

// Tournament picks the fittest of k agents drawn at random (with
// replacement) from ranked, which must be sorted best first.
func Tournament(ranked []Score, k int, rng *rand.Rand) (Score, error) {
	if len(ranked) == 0 {
		return Score{}, fmt.Errorf("tournament over no agents")
	}
	best := len(ranked)
	for i := 0; i < max(1, k); i++ {
		best = min(best, rng.Intn(len(ranked)))
	}
	return ranked[best], nil
}
