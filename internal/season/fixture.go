// Package season runs Arena seasons (later build steps) and validates season
// fixtures. This file serves reference patches to the fake provider.
package season

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"gauntlet/internal/gitx"
	"gauntlet/internal/sandbox"
)

// Fixture serves a season's reference patches. It implements
// llm.FakeFixture. It is used only by the fake provider in tests and fake
// seasons; real agents never see reference patches.
type Fixture struct {
	referenceDir string
	hiddenDir    string // for llm.FakeClaims (may be empty)

	// repo, if set, answers llm.FakeReadiness against its main branch.
	repo  *gitx.Repo
	mu    sync.Mutex
	cache map[string]bool // main commit + ticket + variant -> applies
}

// NewFixture returns a fixture reading from a season's reference directory.
func NewFixture(referenceDir string) *Fixture { return &Fixture{referenceDir: referenceDir} }

// WithRepo makes the fixture answer llm.FakeReadiness against repo's main.
func (f *Fixture) WithRepo(repo *gitx.Repo) *Fixture {
	f.repo, f.cache = repo, map[string]bool{}
	return f
}

// PatchApplies implements llm.FakeReadiness: whether the ticket's patch (the
// sloppy variant if asked) applies to main as it is now.
func (f *Fixture) PatchApplies(ticketID string, sloppy bool) bool {
	if f.repo == nil {
		return true
	}
	patch, ok := f.Patch(ticketID, sloppy)
	if !ok {
		return false
	}
	ctx := context.Background()
	main, err := f.repo.RevParse(ctx, "main")
	if err != nil {
		return false
	}
	key := main + "/" + ticketID
	if sloppy {
		key += "/sloppy"
	}
	f.mu.Lock()
	v, hit := f.cache[key]
	f.mu.Unlock()
	if hit {
		return v
	}
	v, err = f.repo.PatchApplies(ctx, main, patch)
	v = v && err == nil
	f.mu.Lock()
	f.cache[key] = v
	f.mu.Unlock()
	return v
}

// WithClaims makes the fixture answer llm.FakeClaims from a season's hidden
// tests: the repro test for a ticket's sloppy patch is its edge test.
func (f *Fixture) WithClaims(hiddenDir string) *Fixture {
	f.hiddenDir = hiddenDir
	return f
}

// maxClaimBytes matches judge.MaxReproBytes.
const maxClaimBytes = 6000

// ClaimTest implements llm.FakeClaims: the first edge test file of a ticket
// that has a sloppy patch.
func (f *Fixture) ClaimTest(ticketID string) (string, bool) {
	if f.hiddenDir == "" {
		return "", false
	}
	if _, ok := f.Patch(ticketID, true); !ok {
		return "", false
	}
	dir, err := sandbox.SafeJoin(f.hiddenDir, filepath.Join(ticketID, "edge"))
	if err != nil {
		return "", false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "test_") && strings.HasSuffix(e.Name(), ".py") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(dir, names[0]))
	if err != nil || len(data) > maxClaimBytes {
		return "", false
	}
	return string(data), true
}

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
