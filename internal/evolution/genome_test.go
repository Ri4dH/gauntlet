package evolution

import (
	"strings"
	"testing"

	"gauntlet/internal/config"
)

func TestFromSpecAppliesOverridesAndHashesContent(t *testing.T) {
	planning, reads := "detailed", 20
	g := FromSpec(config.GenomeSpec{Model: "m1", Traits: &config.TraitsSpec{
		Planning: &planning, Context: &config.ContextSpec{MaxFileReads: &reads}}}, 1)
	if g.Traits.Planning != "detailed" || g.Traits.Context.MaxFileReads != 20 || g.Traits.MaxTurns != 30 {
		t.Fatalf("genome = %+v", g.Traits)
	}
	if !strings.HasPrefix(g.ID, "g_") || len(g.ID) != 14 {
		t.Fatalf("id = %q", g.ID)
	}
	// The ID ignores generation and parents but not traits.
	same := g
	same.GenerationBorn, same.Parents = 7, []string{"g_x"}
	if same.ComputeID() != g.ID {
		t.Error("ID depends on generation or parents")
	}
	other := g
	other.Traits.SelfReview = !g.Traits.SelfReview
	if other.ComputeID() == g.ID {
		t.Error("ID ignores traits")
	}
}

func TestClampAndValidate(t *testing.T) {
	g := DefaultGenome("m1")
	g.Traits.MaxTurns = 500
	g.BidStrategy.Markup = 0.1
	g.Traits.Planning = "chaotic"
	if err := g.Validate([]string{"m1"}, 1500); err == nil {
		t.Fatal("out-of-range genome validated")
	}
	c := g.Clamp().WithID()
	if c.Traits.MaxTurns != config.MaxMaxTurns || c.BidStrategy.Markup != config.MinMarkup || c.Traits.Planning != "brief" {
		t.Fatalf("clamp = %+v", c)
	}
	if err := c.Validate([]string{"m1"}, 1500); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate([]string{"m2"}, 1500); err == nil {
		t.Fatal("model outside the pool validated")
	}
	if err := c.Validate([]string{"m1"}, 5); err == nil {
		t.Fatal("long addendum validated")
	}
}
