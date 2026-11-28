package evolution

import (
	"fmt"
	"math/rand"
)

var adjectives = []string{
	"brisk", "calm", "clever", "deft", "eager", "fierce", "gentle", "keen", "lucid", "merry",
	"nimble", "plucky", "quick", "quiet", "rapid", "sly", "steady", "swift", "tidy", "witty",
	"bold", "bright", "candid", "daring", "frank", "hardy", "jolly", "lively", "noble", "proud",
}

var animals = []string{
	"otter", "falcon", "badger", "heron", "lynx", "marten", "osprey", "puffin", "raven", "stoat",
	"tapir", "vole", "wombat", "yak", "zebra", "beaver", "civet", "dingo", "egret", "ferret",
	"gecko", "ibis", "jackal", "koala", "lemur", "magpie", "newt", "ocelot", "panda", "quail",
}

// Namer gives agents deterministic adjective-animal names with a
// generation suffix, for example brisk-otter-g1. Names never repeat within a
// season.
type Namer struct {
	rng  *rand.Rand
	used map[string]bool
}

// NewNamer returns a namer driven by a seeded RNG.
func NewNamer(rng *rand.Rand) *Namer { return &Namer{rng: rng, used: map[string]bool{}} }

// Name returns the next unused name for an agent born in generation.
func (n *Namer) Name(generation int) string {
	for {
		base := adjectives[n.rng.Intn(len(adjectives))] + "-" + animals[n.rng.Intn(len(animals))]
		name := fmt.Sprintf("%s-g%d", base, generation)
		if !n.used[name] {
			n.used[name] = true
			return name
		}
	}
}
