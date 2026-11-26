// Package season runs Arena seasons (later build steps) and validates season
// fixtures. This file serves reference patches to the fake provider.
package season

import (
	"os"
	"path/filepath"
	"regexp"

	"gauntlet/internal/sandbox"
)

// Fixture serves a season's reference patches. It implements
// llm.FakeFixture. It is used only by the fake provider in tests and fake
// seasons; real agents never see reference patches.
type Fixture struct {
	referenceDir string
}

// NewFixture returns a fixture reading from a season's reference directory.
func NewFixture(referenceDir string) *Fixture { return &Fixture{referenceDir: referenceDir} }

var patchIDRe = regexp.MustCompile(`^[A-Z][A-Z0-9_-]{0,15}$`)

// Patch implements llm.FakeFixture.
func (f *Fixture) Patch(ticketID string, sloppy bool) (string, bool) {
	if !patchIDRe.MatchString(ticketID) {
		return "", false
	}
	rel := ticketID + ".patch"
	if sloppy {
		rel = filepath.Join("sloppy", rel)
	}
	path, err := sandbox.SafeJoin(f.referenceDir, rel)
	if err != nil {
		return "", false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(data), true
}
