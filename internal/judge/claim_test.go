package judge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixedReference always returns one commit.
type fixedReference struct{ commit string }

func (f fixedReference) ReferenceCommit(context.Context, string) (string, error) {
	return f.commit, nil
}

func TestVerifyClaim(t *testing.T) {
	h := newHarness(t, project)
	ctx := context.Background()
	ref := h.attempt("T01", h.base, map[string]string{"calc.py": "def add(a, b):\n    return a + b\n"})
	h.judge.o.Reference = fixedReference{ref.Head}
	sloppy := h.attempt("T01", h.base, map[string]string{"calc.py": "def add(a, b):\n    return abs(a) + b\n"})

	cases := []struct {
		name, repro string
		want        bool
		reason      string
	}{
		{"verified", "want calc.py: return a + b", true, "passes on the reference"},
		{"passes on attempt", "want calc.py: def add", false, "passes on the attempt"},
		{"fails on reference", "want calc.py: return a * b", false, "also fails on the reference"},
		{"reads hidden tests", "open('/judge/tests/T01/edge/x.py')\nwant calc.py: return a + b", false, "may not use"},
		{"walks up", "p = Path(__file__).parent\nwant calc.py: x", false, "may not use"},
		{"empty", "  ", false, "no repro test"},
		{"too long", strings.Repeat("x", MaxReproBytes+1), false, "longer than"},
	}
	for i, c := range cases {
		ok, reason, err := h.judge.VerifyClaim(ctx, sloppy, BugClaim{ID: "att-c" + string(rune('1'+i)), ReproTest: c.repro})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if ok != c.want || !strings.Contains(reason, c.reason) {
			t.Errorf("%s: verified=%v reason=%q", c.name, ok, reason)
		}
	}
	for _, run := range h.runner.claimRuns {
		if !run.NoHidden || run.ClaimDir == "" {
			t.Fatalf("claim runs must not mount hidden tests: %+v", run)
		}
	}
	// The verified repro joined T01's acceptance set.
	added, _ := filepath.Glob(filepath.Join(h.judge.o.HiddenDir, "T01", "acceptance", "test_claim_*.py"))
	if len(added) != 1 {
		t.Fatalf("acceptance set = %v", added)
	}
	if data, _ := os.ReadFile(added[0]); string(data) != "want calc.py: return a + b" {
		t.Errorf("added test = %q", data)
	}
	if _, _, err := h.judge.VerifyClaim(ctx, sloppy, BugClaim{ID: "../x", ReproTest: "want a: b"}); err == nil {
		t.Error("unsafe claim id accepted")
	}
}

func TestReferenceChainAppliesPatchesInOrder(t *testing.T) {
	h := newHarness(t, project)
	ctx := context.Background()
	a := h.attempt("T01", h.base, map[string]string{"calc.py": "def add(a, b):\n    return a + b\n"})
	b := h.attempt("T02", a.Head, map[string]string{"mul.py": "def mul(a, b):\n    return a * b\n"})
	pa, _ := h.repo.Diff(ctx, h.base, a.Head)
	pb, _ := h.repo.Diff(ctx, a.Head, b.Head)
	calls := 0
	chain := NewReferenceChain(h.repo, h.base, []string{"T01", "T02"}, func(id string) (string, error) {
		calls++
		return map[string]string{"T01": pa, "T02": pb}[id], nil
	})
	treeOf := func(c string) string { tr, _ := h.repo.TreeOf(ctx, c); return tr }
	c1, err := chain.ReferenceCommit(ctx, "T01")
	if err != nil || treeOf(c1) != treeOf(a.Head) {
		t.Fatalf("T01 state wrong: %v", err)
	}
	c2, _ := chain.ReferenceCommit(ctx, "T02")
	fix, _ := chain.ReferenceCommit(ctx, "FIX-001")
	if treeOf(c2) != treeOf(b.Head) || fix != c2 {
		t.Fatal("T02 or fallback state wrong")
	}
	chain.ReferenceCommit(ctx, "T01")
	if calls != 2 {
		t.Errorf("patches applied %d times, want each once", calls)
	}
}
