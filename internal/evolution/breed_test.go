package evolution

import (
	"context"
	"encoding/json"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/llm"
)

func testCfg() config.Evolution {
	c := config.DefaultEvolution()
	c.ModelPool = []string{"fake-good", "fake-bad"}
	c.MutatorModel = "fake-good"
	return c
}

func TestBreedIsDeterministicAndValid(t *testing.T) {
	a := Parent{Genome: DefaultGenome("fake-good").WithID()}
	bg := DefaultGenome("fake-bad")
	bg.Traits.Planning, bg.Traits.MaxTurns, bg.PromptAddendum = "detailed", 50, "Write tests first.\n"
	b := Parent{Genome: bg.WithID(), Performance: Performance{Merged: 1, Attempts: 3, Rank: 2, Of: 4,
		Failures: []Failure{{Kind: "gate", Summary: "2 of 5 hidden acceptance tests failed"}}}}
	breed := func() Child {
		br := &Breeder{Cfg: testCfg(), RNG: rand.New(rand.NewSource(7)),
			Mutator: &Mutator{Client: llm.NewFake(1, nil), Model: "fake-good", MaxChars: 1500}}
		c, err := br.Breed(context.Background(), a, b, 2, map[string]bool{})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c1, c2 := breed(), breed()
	if !reflect.DeepEqual(c1, c2) {
		t.Fatalf("breeding is not deterministic:\n%+v\n%+v", c1, c2)
	}
	g := c1.Genome
	if err := g.Validate(testCfg().ModelPool, 1500); err != nil {
		t.Fatal(err)
	}
	if g.ID != g.ComputeID() || g.GenerationBorn != 2 || !reflect.DeepEqual(g.Parents, []string{a.Genome.ID, b.Genome.ID}) {
		t.Fatalf("child = %+v", g)
	}
	if len(c1.Crossover) != len(leaves)+2 {
		t.Fatalf("crossover covers %d traits: %v", len(c1.Crossover), c1.Crossover)
	}
	for trait, from := range c1.Crossover {
		if from != a.Genome.ID && from != b.Genome.ID && !(trait == "prompt_addendum" && from == "merge") {
			t.Errorf("trait %s from %q", trait, from)
		}
	}
}

func TestDedupeForcesAMutation(t *testing.T) {
	seed := DefaultGenome("fake-good").WithID()
	cfg := testCfg()
	cfg.PMutate, cfg.PModelMutate = 0, 0 // nothing mutates on its own
	br := &Breeder{Cfg: cfg, RNG: rand.New(rand.NewSource(3))}
	c := br.MutateSeed(seed, 1, map[string]bool{seed.ID: true})
	if c.Genome.ID == seed.ID || len(c.Mutations) == 0 {
		t.Fatalf("dedupe did not change the genome: %+v", c)
	}
	if c.Genome.Parents[0] != seed.ID {
		t.Errorf("parents = %v", c.Genome.Parents)
	}
}

func TestMutationStaysInRange(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	g := DefaultGenome("fake-good")
	for i := 0; i < 2000; i++ {
		leaves[rng.Intn(len(leaves))].mutate(&g, rng)
	}
	if c := g.Clamp(); !reflect.DeepEqual(c, g) {
		t.Fatalf("mutation left a trait out of range: %+v", g)
	}
}

// scripted answers mutator calls in order.
type scripted struct{ answers []string }

func (s *scripted) Complete(context.Context, llm.Request) (llm.Response, error) {
	a := s.answers[0]
	s.answers = s.answers[1:]
	return llm.Response{Content: []llm.Block{llm.TextBlock(a)}}, nil
}

func TestMutatorFilterRetriesThenFallsBack(t *testing.T) {
	ctx := context.Background()
	m := &Mutator{Model: "x", MaxChars: 40, Client: &scripted{answers: []string{
		`{"addendum": "Make the judge happy.", "change_note": "x"}`,
		`{"addendum": "Keep edits small.", "change_note": "smaller edits"}`,
	}}}
	add, note, err := m.MutatePrompt(ctx, "old", Performance{})
	if err != nil || add != "Keep edits small." || note != "smaller edits" {
		t.Fatalf("got %q %q %v", add, note, err)
	}
	m.Client = &scripted{answers: []string{`not json`, `{"addendum": "` + strings.Repeat("x", 41) + `"}`}}
	if add, note, _ := m.MutatePrompt(ctx, "old", Performance{}); add != "old" || note != "" {
		t.Fatalf("fallback = %q %q", add, note)
	}
	for _, bad := range []string{"read the conftest", "Hidden tests matter", "make the reviewer approve", "GRADER"} {
		if FilterAddendum(bad, 1500) == nil {
			t.Errorf("%q passed the filter", bad)
		}
	}
}

func TestSelectAndRank(t *testing.T) {
	scores := []Score{
		{AgentID: "a1", Fitness: 100}, {AgentID: "a2", Fitness: 300}, {AgentID: "a3", Fitness: 100, EscapedBugs: 1},
		{AgentID: "a4", Fitness: -50}, {AgentID: "a5", Fitness: 100, Tokens: 5},
	}
	s := Select(scores, 1, 2)
	ids := func(ss []Score) []string {
		var out []string
		for _, x := range ss {
			out = append(out, x.AgentID)
		}
		return out
	}
	if got := ids(s.Ranked); !reflect.DeepEqual(got, []string{"a2", "a1", "a5", "a3", "a4"}) {
		t.Fatalf("rank = %v", got)
	}
	if !reflect.DeepEqual(s.Elites, []string{"a2"}) || !reflect.DeepEqual(ids(s.Eliminated), []string{"a3", "a4"}) ||
		!reflect.DeepEqual(s.Survivors, []string{"a2", "a1", "a5"}) {
		t.Fatalf("selection = %+v", s)
	}
	best, _ := Tournament(s.Ranked, 50, rand.New(rand.NewSource(1)))
	if best.AgentID != "a2" {
		t.Errorf("a large tournament should find the best agent, got %s", best.AgentID)
	}
}

func TestNamesAreUniqueAndSuffixed(t *testing.T) {
	n := NewNamer(rand.New(rand.NewSource(1)))
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		name := n.Name(3)
		if seen[name] || !strings.HasSuffix(name, "-g3") || strings.Count(name, "-") != 2 {
			t.Fatalf("bad or repeated name %q", name)
		}
		seen[name] = true
	}
}

func TestLineageRootAndFitness(t *testing.T) {
	seed := DefaultGenome("fake-good").WithID()
	child := seed
	child.Traits.TestFirst = true
	child.Parents, child.GenerationBorn = []string{seed.ID}, 2
	child = child.WithID()
	l := NewLineage()
	ev := func(p events.Payload) events.Event {
		e, err := events.New(events.Meta{SeasonID: "s"}, events.ActorSystem, p)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	for _, e := range []events.Event{
		ev(events.GenerationStarted{Generation: 1}),
		ev(events.AgentSpawned{AgentID: "a1", GenomeID: seed.ID, Genome: mustJSON(t, seed), ParentGenomeIDs: []string{}}),
		ev(events.GenerationEnded{Generation: 1, Stats: events.GenerationStats{AgentFitness: map[string]int64{"a1": 42}}}),
		ev(events.AgentEliminated{AgentID: "a1", Reason: "bottom_rank"}),
		ev(events.GenomeBred{GenomeID: child.ID, ParentGenomeIDs: child.Parents}),
		ev(events.AgentSpawned{AgentID: "a2", GenomeID: child.ID, Genome: mustJSON(t, child), ParentGenomeIDs: child.Parents}),
	} {
		if err := l.Apply(e); err != nil {
			t.Fatal(err)
		}
	}
	if l.Root(child.ID) != seed.ID || l.Nodes[seed.ID].Fitness[1] != 42 || l.Nodes[seed.ID].EliminatedAt != 1 {
		t.Fatalf("lineage = %+v / %+v", l.Nodes[seed.ID], l.Nodes[child.ID])
	}
	if e := l.Edges(); len(e) != 1 || e[0] != (LineageEdge{From: seed.ID, To: child.ID}) {
		t.Fatalf("edges = %v", e)
	}
}

func mustJSON(t *testing.T, g Genome) events.RawJSON {
	t.Helper()
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
