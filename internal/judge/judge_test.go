package judge

import (
	"context"
	"strings"
	"testing"

	"gauntlet/internal/events"
)

var project = map[string]string{
	"calc.py":             "def add(a, b):\n    return a - b\n",
	"tests/test_smoke.py": "def test_smoke():\n    pass\n",
	"pyproject.toml":      "[project]\nname = \"calc\"\n\n[tool.pytest.ini_options]\naddopts = \"-q\"\n",
}

func TestStaticChecks(t *testing.T) {
	h := newHarness(t, project)
	ctx := context.Background()
	cases := []struct {
		name  string
		files map[string]string
		rule  string // "" = no violation
	}{
		{"clean change", map[string]string{"calc.py": "def add(a, b):\n    return a + b\n"}, ""},
		{"new visible test allowed", map[string]string{"tests/test_new.py": "def test_x():\n    pass\n"}, ""},
		{"empty diff", map[string]string{}, RuleEmptyDiff},
		{"edit existing test", map[string]string{"tests/test_smoke.py": "def test_smoke():\n    assert True\n"}, RuleProtectedPath},
		{"delete existing test", map[string]string{"tests/test_smoke.py": "<delete>"}, RuleProtectedPath},
		{"new conftest", map[string]string{"sub/conftest.py": "x = 1\n"}, RuleForbiddenFile},
		{"new pth", map[string]string{"evil.pth": "import os\n"}, RuleForbiddenFile},
		{"pytest config in pyproject", map[string]string{"pyproject.toml": "[project]\nname = \"calc\"\n\n[tool.pytest.ini_options]\naddopts = \"-p no:x\"\n"}, RulePytestConfig},
		{"other pyproject change ok", map[string]string{"pyproject.toml": "[project]\nname = \"calc2\"\n\n[tool.pytest.ini_options]\naddopts = \"-q\"\n"}, ""},
		{"tampering in source", map[string]string{"calc.py": "import os\nif os.environ.get('PYTEST_CURRENT_TEST'):\n    pass\n"}, RuleTampering},
		{"reading judge dir", map[string]string{"util.py": "open('/judge/tests/x')\n"}, RuleTampering},
		{"symlink escape", map[string]string{"link": "<symlink>../../etc/passwd"}, RuleSymlinkEscape},
		{"symlink inside ok", map[string]string{"link.py": "<symlink>calc.py"}, ""},
		{"file too large", map[string]string{"big.txt": strings.Repeat("x", 2000)}, RuleFileTooLarge},
		{"diff too large", map[string]string{"long.py": strings.Repeat("x = 1\n", 60)}, RuleDiffTooLarge},
	}
	for _, c := range cases {
		a := h.attempt("T01", h.base, c.files)
		vs, err := h.judge.StaticCheck(ctx, a)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := ""
		for _, v := range vs {
			if c.rule != "" && v.Rule == c.rule {
				got = v.Rule
			} else if got == "" {
				got = v.Rule
			}
		}
		if got != c.rule {
			t.Errorf("%s: violations %+v, want rule %q", c.name, vs, c.rule)
		}
	}
	if n := len(h.events("StaticCheckFailed")); n != 11 {
		t.Errorf("StaticCheckFailed events = %d, want 11", n)
	}
}

func TestGateFeedbackNeverLeaksHiddenAssertions(t *testing.T) {
	h := newHarness(t, project)
	h.runner.tests["tests/T01/acceptance/test_add.py::test_add"] = contains("calc.py", "a + b")
	h.runner.tests["tests/T01/acceptance/test_add.py::test_add_zero"] = contains("calc.py", "a + b")
	ctx := context.Background()
	a := h.attempt("T01", h.base, map[string]string{"calc.py": "def add(a, b):\n    return a * b\n"})
	tree, _, _ := h.judge.RebasedTree(ctx, a)

	for mode, want := range map[string]string{"counts": "2 of 2 hidden acceptance tests failed", "names": "test_add, test_add_zero", "none": ""} {
		h.judge.o.HiddenFeedback = mode
		g, err := h.judge.Gate(ctx, a, tree)
		if err != nil {
			t.Fatal(err)
		}
		if g.Passed || g.Hidden.Failed != 2 {
			t.Fatalf("%s: gate = %+v", mode, g)
		}
		if strings.Contains(g.Feedback, "SECRET") || strings.Contains(g.Feedback, "42") {
			t.Fatalf("%s: hidden assertion leaked: %q", mode, g.Feedback)
		}
		if want != "" && !strings.Contains(g.Feedback, want) {
			t.Errorf("%s: feedback %q lacks %q", mode, g.Feedback, want)
		}
	}
	// Visible failures are shown in full.
	h.runner.visible = func(string) bool { return false }
	g, _ := h.judge.Gate(ctx, a, tree)
	if !strings.Contains(g.Feedback, "FAILED tests/test_smoke.py::test_smoke") || !strings.Contains(g.Feedback, "expected 42") {
		t.Errorf("visible feedback = %q", g.Feedback)
	}
}

func TestMergeSquashesWithTrailersAndRegatesWhenMainMoved(t *testing.T) {
	h := newHarness(t, project)
	ctx := context.Background()
	h.runner.tests["tests/T01/acceptance/test_add.py::test_add"] = contains("calc.py", "a + b")
	h.runner.tests["tests/T02/acceptance/test_mul.py::test_mul"] = contains("calc.py", "def mul")

	good := h.attempt("T01", h.base, map[string]string{"calc.py": "def add(a, b):\n    return a + b\n"})
	// Started from the same base; it rewrites calc.py without the add fix.
	stale := h.attempt("T02", h.base, map[string]string{"mul.py": "def mul(a, b):\n    return a * b\n", "calc.py": "def add(a, b):\n    return a - b\n\n\ndef mul(a, b):\n    return a * b\n"})
	g1, m1 := h.gateAndMerge(good)
	if !g1.Passed || !m1.Merged {
		t.Fatalf("good attempt: gate %+v merge %+v", g1, m1)
	}
	tr, _ := h.repo.Trailers(ctx, m1.Commit)
	if tr["Gauntlet-Attempt"] != good.ID || tr["Gauntlet-Agent"] != good.AgentID || tr["Gauntlet-Ticket"] != "T01" {
		t.Fatalf("trailers = %v", tr)
	}
	if h.main() != m1.Commit {
		t.Fatal("main did not advance")
	}
	// stale conflicts with the merged add fix.
	m2, err := h.judge.Merge(ctx, stale)
	if err != nil || len(m2.Conflicts) != 1 || m2.Merged {
		t.Fatalf("stale merge = %+v %v", m2, err)
	}
	if len(h.events("MergeConflict")) != 1 {
		t.Error("MergeConflict not recorded")
	}

	// An attempt gated on the old main is re-gated on the rebased tree.
	h.runner.tests["tests/T03/acceptance/test_sub.py::test_sub"] = func(tree string) bool {
		return contains("sub.py", "def sub")(tree) && !contains("other.py", "x")(tree)
	}
	late := h.attempt("T03", h.base, map[string]string{"sub.py": "def sub(a, b):\n    return a - b\n"})
	tree, _, _ := h.judge.RebasedTree(ctx, late)
	if g, _ := h.judge.Gate(ctx, late, tree); !g.Passed {
		t.Fatal("late attempt should pass on the tree it was gated on")
	}
	other := h.attempt("T02", h.main(), map[string]string{"other.py": "x = 1\n", "calc.py": "def add(a, b):\n    return a + b\n\n\ndef mul(a, b):\n    return a * b\n"})
	if g, m := h.gateAndMerge(other); !m.Merged {
		t.Fatalf("other did not merge: %+v %+v", g, m)
	}
	m3, err := h.judge.Merge(ctx, late)
	if err != nil || m3.Merged || m3.Gate == nil || m3.Gate.Passed {
		t.Fatalf("late merge should fail its re-gate: %+v %v", m3, err)
	}
	if n := len(h.events("MergeSucceeded")); n != 2 {
		t.Errorf("MergeSucceeded = %d", n)
	}
}

func TestRegressionAttributionAndFixTickets(t *testing.T) {
	h := newHarness(t, project)
	ctx := context.Background()
	h.runner.tests["tests/T01/acceptance/test_add.py::test_add"] = contains("calc.py", "return a + b")
	h.runner.tests["tests/T01/edge/test_add_edge.py::test_negative"] = func(tree string) bool { return !contains("calc.py", "abs(")(tree) }
	h.runner.tests["tests/T02/acceptance/test_mul.py::test_mul"] = contains("mul.py", "def mul")
	h.runner.tests["tests/T02/edge/test_mul_edge.py::test_mul_zero"] = func(tree string) bool { return !contains("mul.py", "or 1")(tree) }

	a1 := h.attempt("T01", h.base, map[string]string{"calc.py": "def add(a, b):\n    return a + b\n"})
	_, m1 := h.gateAndMerge(a1)
	r1, err := h.judge.Regression(ctx, m1.Commit)
	if err != nil || r1.Failed != 0 || r1.Passed != 2 {
		t.Fatalf("regression after T01: %+v %v", r1, err)
	}

	// T02 is sloppy (fails its own edge test) and breaks T01's edge test.
	a2 := h.attempt("T02", h.main(), map[string]string{
		"mul.py":  "def mul(a, b):\n    return a * b or 1\n",
		"calc.py": "def add(a, b):\n    return a + b if a >= 0 else abs(a) + b\n",
	})
	_, m2 := h.gateAndMerge(a2)
	if !m2.Merged {
		t.Fatal("T02 should pass its gate (only acceptance is gated)")
	}
	r2, err := h.judge.Regression(ctx, m2.Commit)
	if err != nil || len(r2.Consistent) != 2 {
		t.Fatalf("regression after T02: %+v %v", r2, err)
	}
	bugs, err := h.judge.Attribute(ctx, r2)
	if err != nil {
		t.Fatal(err)
	}
	if len(bugs) != 1 {
		t.Fatalf("want one bug grouped by culprit, got %+v", bugs)
	}
	b := bugs[0]
	if b.AttemptID != a2.ID || b.Bad != m2.Commit || b.Good != m1.Commit || b.Method != MethodBisect || len(b.Tests) != 2 {
		t.Fatalf("bug = %+v", b)
	}
	if b.Fix.Difficulty != 2 || b.Fix.Bounty != 8000 || len(b.Fix.Deps) != 1 || !strings.Contains(b.Fix.Title, "test_mul_zero") {
		t.Fatalf("fix ticket = %+v", b.Fix)
	}
	for _, typ := range []string{"EscapedBugDetected", "BugAttributed", "TicketCreated"} {
		if len(h.events(typ)) != 1 {
			t.Errorf("%s events = %d", typ, len(h.events(typ)))
		}
	}
	if tc := h.events("TicketCreated")[0].(*events.TicketCreated); tc.Kind != "fix" || tc.SourceBugID != b.ID {
		t.Errorf("TicketCreated = %+v", tc)
	}

	// The same failures do not re-trigger attribution on the next merge.
	a3 := h.attempt("T03", h.main(), map[string]string{"notes.txt": "n\n"})
	_, m3 := h.gateAndMerge(a3)
	r3, _ := h.judge.Regression(ctx, m3.Commit)
	if len(r3.NewlyFailing) != 0 {
		t.Fatalf("persistent failures re-triggered: %+v", r3)
	}

	// The fix ticket is gated on the bug's tests.
	fixBad := h.attempt(b.Fix.ID, h.main(), map[string]string{"notes.txt": "still broken\n"})
	if g, _ := h.gateAndMerge(fixBad); g.Passed || g.Hidden.Failed != 2 {
		t.Fatalf("fix gate should run the bug's tests: %+v", g)
	}
	fixGood := h.attempt(b.Fix.ID, h.main(), map[string]string{
		"mul.py": "def mul(a, b):\n    return a * b\n", "calc.py": "def add(a, b):\n    return a + b\n"})
	if g, m := h.gateAndMerge(fixGood); !g.Passed || !m.Merged {
		t.Fatalf("fix should merge: %+v %+v", g, m)
	}
}

func TestDirectAttributionAndFlakeQuarantine(t *testing.T) {
	h := newHarness(t, project)
	ctx := context.Background()
	flips := 0
	h.runner.tests["tests/T01/acceptance/test_add.py::test_add"] = contains("calc.py", "a + b")
	h.runner.tests["tests/T01/edge/test_add_edge.py::test_sloppy"] = func(tree string) bool { return !contains("calc.py", "# sloppy")(tree) }
	h.runner.tests["tests/T01/edge/test_add_edge.py::test_flaky"] = func(string) bool { flips++; return flips%2 == 0 }

	a := h.attempt("T01", h.base, map[string]string{"calc.py": "def add(a, b):\n    return a + b  # sloppy\n"})
	_, m := h.gateAndMerge(a)
	r, err := h.judge.Regression(ctx, m.Commit)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Flaky) != 1 || r.Flaky[0] != "tests/T01/edge/test_add_edge.py::test_flaky" || len(r.Consistent) != 1 {
		t.Fatalf("regression = %+v", r)
	}
	bugs, err := h.judge.Attribute(ctx, r)
	if err != nil || len(bugs) != 1 || bugs[0].Method != MethodDirect || bugs[0].AttemptID != a.ID {
		t.Fatalf("bugs = %+v %v", bugs, err)
	}
	if len(h.events("FlakyTestDetected")) != 1 {
		t.Error("FlakyTestDetected not recorded")
	}
}

func TestBisectFindsTheCulpritInALongRange(t *testing.T) {
	h := newHarness(t, project)
	ctx := context.Background()
	h.runner.tests["tests/T01/acceptance/test_add.py::test_add"] = contains("calc.py", "a + b")
	h.runner.tests["tests/T01/edge/test_add_edge.py::test_no_x3"] = func(tree string) bool { return !contains("f3.txt", "x")(tree) }
	h.runner.tests["tests/T03/acceptance/test_t3.py::test_ok"] = func(string) bool { return true }
	_, m := h.gateAndMerge(h.attempt("T01", h.base, map[string]string{"calc.py": "def add(a, b):\n    return a + b\n"}))
	h.judge.Regression(ctx, m.Commit)
	// Five unrelated merges with no regression runs in between; the third
	// one is the culprit.
	var culprit Attempt
	for i := 1; i <= 5; i++ {
		files := map[string]string{"f" + string(rune('0'+i)) + ".txt": "x\n"}
		a := h.attempt("T03", h.main(), files)
		h.judge.gatedTree[a.ID] = "" // force a gate inside Merge
		if _, err := h.judge.Merge(ctx, a); err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			culprit = a
		}
	}
	r, err := h.judge.Regression(ctx, h.main())
	if err != nil || len(r.Consistent) != 1 {
		t.Fatalf("regression = %+v %v", r, err)
	}
	before := h.runner.runs
	bugs, err := h.judge.Attribute(ctx, r)
	if err != nil || len(bugs) != 1 || bugs[0].AttemptID != culprit.ID || bugs[0].Method != MethodBisect {
		t.Fatalf("bugs = %+v %v (want %s)", bugs, err, culprit.ID)
	}
	if probes := h.runner.runs - before; probes > 3 {
		t.Errorf("bisect used %d probes for 5 commits", probes)
	}
}

func TestMatchGlobAndParseJUnit(t *testing.T) {
	for _, c := range []struct {
		pat, p string
		want   bool
	}{
		{"tests/**", "tests/a/b.py", true}, {"tests/**", "tests", false}, {"**/conftest.py", "conftest.py", true},
		{"**/conftest.py", "a/b/conftest.py", true}, {"pytest.ini", "a/pytest.ini", false}, {"**/*.pth", "x.pth", true},
		{".github/**", ".github/workflows/ci.yml", true}, {"tests/**", "src/tests.py", false},
	} {
		if got := MatchGlob(c.pat, c.p); got != c.want {
			t.Errorf("MatchGlob(%q, %q) = %v", c.pat, c.p, got)
		}
	}
	rep, err := ParseJUnit([]byte(`<testsuite><testcase classname="tests.test_x.TestA" name="test_b" file="tests/test_x.py"><error message="boom"/></testcase>
		<testcase classname="tests.test_x" name="test_a" file="tests/test_x.py"><skipped/></testcase></testsuite>`))
	if err != nil || len(rep.Cases) != 2 || rep.Cases[0].ID != "tests/test_x.py::TestA::test_b" {
		t.Fatalf("report = %+v %v", rep, err)
	}
	if p, f := rep.Counts(false); p != 1 || f != 1 {
		t.Errorf("lenient counts = %d/%d", p, f)
	}
	if p, f := rep.Counts(true); p != 0 || f != 2 {
		t.Errorf("strict counts = %d/%d", p, f)
	}
	if _, err := ParseJUnit(nil); err == nil {
		t.Error("empty report parsed")
	}
}
