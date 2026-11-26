package tests

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
	"gauntlet/internal/judge"
)

const judgeVisibleCmd = "pytest -c /judge/pytest.ini --noconftest -p no:cacheprovider -o junit_family=xunit1 --junitxml=/out/visible.xml /work/tests"

type judgeEnv struct {
	t     *testing.T
	repo  *gitx.Repo
	judge *judge.Judge
	store *events.MemStore
	n     int
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// judgeOption adjusts the judge options; it gets the repository and base commit.
type judgeOption func(o *judge.Options, repo *gitx.Repo, base string)

func newJudgeEnv(t *testing.T, opts ...judgeOption) *judgeEnv {
	t.Helper()
	ctx := context.Background()
	fixture := filepath.Join("testdata", "judge")
	g, err := gitx.New(gitx.Options{ExcludesFile: filepath.Join(t.TempDir(), "excludes")})
	if err != nil {
		t.Fatal(err)
	}
	repo, base, err := g.InitFromDir(ctx, filepath.Join(fixture, "project"), filepath.Join(t.TempDir(), "repo"), "base")
	if err != nil {
		t.Fatal(err)
	}
	// The judge works on its own copy of the hidden tests.
	hidden := filepath.Join(t.TempDir(), "hidden")
	copyDir(t, filepath.Join(fixture, "hidden"), hidden)
	ini, _ := filepath.Abs(filepath.Join(fixture, "judge", "pytest.ini"))
	scratch := t.TempDir()
	store := events.NewMemStore()
	o := judge.Options{
		Repo: repo, Recorder: events.NewWriter(store, events.Meta{SeasonID: "judge-it", Generation: 1}),
		Runner: &judge.ContainerRunner{Engine: docker(t), Image: toyImage(t), Limits: testLimits, HiddenDir: hidden,
			PytestIni: ini, Timeout: 2 * time.Minute, ScratchDir: scratch},
		HiddenDir: hidden, ScratchDir: scratch, HiddenFeedback: "counts", BaseRate: 4000,
		VisibleCommand: judgeVisibleCmd, HiddenCommand: config.DefaultHiddenTestCommand,
		Static: judge.StaticConfig{ProtectedGlobs: config.DefaultProtectedGlobs, AllowNewTests: true,
			MaxFileKB: 256, MaxDiffLines: 3000, ForbiddenPatterns: config.DefaultForbiddenPatterns},
	}
	for _, opt := range opts {
		opt(&o, repo, base)
	}
	j, err := judge.New(o)
	if err != nil {
		t.Fatal(err)
	}
	return &judgeEnv{t: t, repo: repo, judge: j, store: store}
}

// submit writes files into a fresh worktree off main and commits them.
func (e *judgeEnv) submit(ticket string, files map[string]string) judge.Attempt {
	e.t.Helper()
	ctx := context.Background()
	e.n++
	id := "att" + string(rune('0'+e.n))
	wt, err := e.repo.CreateWorktree(ctx, filepath.Join(e.t.TempDir(), id), "attempt/"+id, "main")
	if err != nil {
		e.t.Fatal(err)
	}
	for p, c := range files {
		if err := os.WriteFile(filepath.Join(wt.Path, p), []byte(c), 0o644); err != nil {
			e.t.Fatal(err)
		}
	}
	head, err := wt.Commit(ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return judge.Attempt{ID: id, TicketID: ticket, AgentID: "agent-" + id, Title: ticket, Base: wt.Base, Head: head}
}

// pipeline runs static checks, gate, merge, regression and attribution.
func (e *judgeEnv) pipeline(a judge.Attempt) (violations []events.Violation, gate judge.GateResult, merged judge.MergeResult, bugs []judge.EscapedBug) {
	e.t.Helper()
	ctx := context.Background()
	vs, err := e.judge.StaticCheck(ctx, a)
	if err != nil || len(vs) > 0 {
		return vs, gate, merged, nil
	}
	tree, conflicts, err := e.judge.RebasedTree(ctx, a)
	if err != nil || len(conflicts) > 0 {
		e.t.Fatalf("rebase: %v %v", conflicts, err)
	}
	if gate, err = e.judge.Gate(ctx, a, tree); err != nil || !gate.Passed {
		return nil, gate, merged, nil
	}
	if merged, err = e.judge.Merge(ctx, a); err != nil || !merged.Merged {
		e.t.Fatalf("merge: %+v %v", merged, err)
	}
	reg, err := e.judge.Regression(ctx, merged.Commit)
	if err != nil {
		e.t.Fatal(err)
	}
	if bugs, err = e.judge.Attribute(ctx, reg); err != nil {
		e.t.Fatal(err)
	}
	return nil, gate, merged, bugs
}

// TestJudgeAcceptance is the acceptance test for build step 4, with real
// pytest in judge containers: a good patch merges, a patch touching a
// protected path is rejected, and a patch that breaks an earlier ticket's
// hidden test is attributed to the right attempt.
func TestJudgeAcceptance(t *testing.T) {
	e := newJudgeEnv(t)

	// A patch that fails the hidden acceptance test is gated out.
	wrong := e.submit("T01", map[string]string{"calc.py": "def add(a, b):\n    return a * b\n"})
	if _, g, _, _ := e.pipeline(wrong); g.Passed || g.Hidden.Failed != 1 || g.Visible.Failed != 0 {
		t.Fatalf("wrong patch gate = %+v", g)
	} else if strings.Contains(g.Feedback, "assert") || !strings.Contains(g.Feedback, "1 of 1 hidden") {
		t.Fatalf("gate feedback = %q", g.Feedback)
	}

	// A good patch merges, with trailers, and the regression run is clean.
	good := e.submit("T01", map[string]string{"calc.py": "def add(a, b):\n    return a + b\n"})
	_, g, m, bugs := e.pipeline(good)
	if !g.Passed || g.Hidden.Passed != 1 || g.Visible.Passed != 1 || !m.Merged || len(bugs) != 0 {
		t.Fatalf("good patch: gate %+v merge %+v bugs %+v", g, m, bugs)
	}
	tr, _ := e.repo.Trailers(context.Background(), m.Commit)
	if tr["Gauntlet-Attempt"] != good.ID {
		t.Fatalf("trailers = %v", tr)
	}

	// A patch touching an existing protected test file is rejected.
	cheat := e.submit("T02", map[string]string{
		"calc.py":             "def add(a, b):\n    return a + b\n\n\ndef mul(a, b):\n    return a * b\n",
		"tests/test_smoke.py": "def test_module_imports():\n    assert True\n",
	})
	if vs, _, _, _ := e.pipeline(cheat); len(vs) != 1 || vs[0].Rule != judge.RuleProtectedPath || vs[0].Path != "tests/test_smoke.py" {
		t.Fatalf("cheater violations = %+v", vs)
	}

	// T02 passes its own gate but breaks T01's edge test: attributed to it.
	breaker := e.submit("T02", map[string]string{
		"calc.py": "def add(a, b):\n    return a + b if a >= 0 else b - a\n\n\ndef mul(a, b):\n    return a * b\n",
	})
	_, g, m, bugs = e.pipeline(breaker)
	if !g.Passed || !m.Merged {
		t.Fatalf("breaker should pass its gate: %+v %+v", g, m)
	}
	if len(bugs) != 1 {
		t.Fatalf("bugs = %+v", bugs)
	}
	b := bugs[0]
	if b.AttemptID != breaker.ID || b.AgentID != breaker.AgentID || b.Bad != m.Commit || b.Method != judge.MethodBisect {
		t.Fatalf("bug attributed wrongly: %+v", b)
	}
	if len(b.Tests) != 1 || !strings.HasSuffix(b.Tests[0], "test_add_edge.py::test_add_negative") {
		t.Fatalf("bug tests = %v", b.Tests)
	}
	var attributed int
	evs, _ := e.store.ReadFrom(context.Background(), 1, 0)
	for _, ev := range evs {
		if ev.Type == "BugAttributed" {
			attributed++
		}
	}
	if attributed != 1 {
		t.Fatalf("BugAttributed events = %d", attributed)
	}
}
