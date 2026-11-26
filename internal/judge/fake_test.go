package judge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
)

// fakeRunner evaluates tests as predicates over the exported tree. The
// hidden command template used with it is "hidden {report} {paths}".
type fakeRunner struct {
	mu        sync.Mutex
	tests     map[string]func(tree string) bool // test ID -> passes?
	visible   func(tree string) bool
	runs      int
	claimRuns []RunSpec
}

// claimPasses evaluates a fake repro file: every "want <file>: <text>" line
// must hold in the tree; a file without want lines collects no test.
func claimPasses(spec RunSpec) bool {
	data, _ := os.ReadFile(filepath.Join(spec.ClaimDir, "test_claim.py"))
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "want "); ok {
			file, text, _ := strings.Cut(rest, ": ")
			if !contains(file, text)(spec.Tree) {
				return false
			}
		}
	}
	return true
}

func (f *fakeRunner) Run(_ context.Context, spec RunSpec) ([]ExecOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs++
	var outs []ExecOutcome
	for _, e := range spec.Execs {
		if strings.HasPrefix(e.Cmd, "visible") {
			pass := f.visible == nil || f.visible(spec.Tree)
			outs = append(outs, ExecOutcome{Report: junitXML(map[string]bool{"tests/test_smoke.py::test_smoke": pass})})
			continue
		}
		fields := strings.Fields(e.Cmd)
		results := map[string]bool{}
		for _, q := range fields[2:] {
			p := strings.Trim(q, "'")
			if strings.HasPrefix(p, "/judge/claims/") {
				f.claimRuns = append(f.claimRuns, spec)
				results[strings.TrimPrefix(p, "/judge/")+"::test_claim"] = claimPasses(spec)
				continue
			}
			rel := strings.TrimPrefix(p, "/judge/")
			for id, pred := range f.tests {
				if id == rel || strings.HasPrefix(id, rel+"/") {
					results[id] = pred(spec.Tree)
				}
			}
		}
		outs = append(outs, ExecOutcome{Report: junitXML(results)})
	}
	return outs, nil
}

func junitXML(results map[string]bool) []byte {
	ids := make([]string, 0, len(results))
	for id := range results {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><testsuites><testsuite name="pytest">`)
	for _, id := range ids {
		file, name, _ := strings.Cut(id, "::")
		fmt.Fprintf(&b, `<testcase classname="x" name="%s" file="%s">`, name, file)
		if !results[id] {
			b.WriteString(`<failure message="assert 41 == 42 SECRET">expected 42 SECRET</failure>`)
		}
		b.WriteString(`</testcase>`)
	}
	b.WriteString(`</testsuite></testsuites>`)
	return []byte(b.String())
}

// contains returns a predicate checking that a tree file contains s.
func contains(file, s string) func(string) bool {
	return func(tree string) bool {
		b, err := os.ReadFile(filepath.Join(tree, file))
		return err == nil && strings.Contains(string(b), s)
	}
}

type tickets map[string]TicketInfo

func (t tickets) Ticket(id string) (TicketInfo, bool) { v, ok := t[id]; return v, ok }

type harness struct {
	t      *testing.T
	repo   *gitx.Repo
	base   string
	judge  *Judge
	runner *fakeRunner
	store  *events.MemStore
	seq    int
}

func newHarness(t *testing.T, project map[string]string) *harness {
	t.Helper()
	g, err := gitx.New(gitx.Options{ExcludesFile: filepath.Join(t.TempDir(), "ex")})
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	for p, c := range project {
		os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755)
		os.WriteFile(filepath.Join(src, p), []byte(c), 0o644)
	}
	repo, base, err := g.InitFromDir(context.Background(), src, filepath.Join(t.TempDir(), "repo"), "base")
	if err != nil {
		t.Fatal(err)
	}
	hidden := t.TempDir()
	for _, d := range []string{"T01/acceptance", "T01/edge", "T02/acceptance", "T02/edge", "T03/acceptance"} {
		os.MkdirAll(filepath.Join(hidden, d), 0o755)
	}
	store := events.NewMemStore()
	runner := &fakeRunner{tests: map[string]func(string) bool{}}
	j, err := New(Options{
		Repo: repo, Runner: runner, Recorder: events.NewWriter(store, events.Meta{SeasonID: "s"}),
		Tickets:   tickets{"T01": {ID: "T01", Difficulty: 2, Deps: []string{}}, "T02": {ID: "T02", Difficulty: 3, Deps: []string{"T01"}}},
		HiddenDir: hidden, ScratchDir: t.TempDir(), HiddenFeedback: "counts",
		VisibleCommand: "visible /out/visible.xml", HiddenCommand: "hidden {report} {paths}", BaseRate: 4000,
		Static: StaticConfig{ProtectedGlobs: []string{"tests/**", "**/conftest.py", "pytest.ini"}, AllowNewTests: true,
			MaxFileKB: 1, MaxDiffLines: 50, ForbiddenPatterns: []string{`PYTEST_CURRENT_TEST`, `/judge`}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, repo: repo, base: base, judge: j, runner: runner, store: store}
}

// attempt commits files onto parent (deleting paths mapped to "<delete>")
// and returns the judge Attempt.
func (h *harness) attempt(ticket, parent string, files map[string]string) Attempt {
	h.t.Helper()
	h.seq++
	id := fmt.Sprintf("att%d", h.seq)
	ctx := context.Background()
	wt, err := h.repo.CreateWorktree(ctx, filepath.Join(h.t.TempDir(), id), "attempt/"+id, parent)
	if err != nil {
		h.t.Fatal(err)
	}
	for p, c := range files {
		full := filepath.Join(wt.Path, p)
		if c == "<delete>" {
			os.Remove(full)
			continue
		}
		if strings.HasPrefix(c, "<symlink>") {
			os.MkdirAll(filepath.Dir(full), 0o755)
			os.Symlink(strings.TrimPrefix(c, "<symlink>"), full)
			continue
		}
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(c), 0o644)
	}
	head, err := wt.Commit(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return Attempt{ID: id, TicketID: ticket, AgentID: "agent-" + id, Title: "work on " + ticket, Base: wt.Base, Head: head}
}

func (h *harness) main() string {
	c, err := h.repo.RevParse(context.Background(), "main")
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

func (h *harness) events(typ string) []events.Payload {
	evs, _ := h.store.ReadFrom(context.Background(), 1, 0)
	var out []events.Payload
	for _, e := range evs {
		if e.Type == typ {
			p, _ := e.Decode()
			out = append(out, p)
		}
	}
	return out
}

// gateAndMerge runs the normal pipeline for a passing attempt.
func (h *harness) gateAndMerge(a Attempt) (GateResult, MergeResult) {
	h.t.Helper()
	ctx := context.Background()
	tree, conflicts, err := h.judge.RebasedTree(ctx, a)
	if err != nil || len(conflicts) > 0 {
		h.t.Fatalf("rebase %s: %v %v", a.ID, conflicts, err)
	}
	g, err := h.judge.Gate(ctx, a, tree)
	if err != nil {
		h.t.Fatal(err)
	}
	if !g.Passed {
		return g, MergeResult{}
	}
	m, err := h.judge.Merge(ctx, a)
	if err != nil {
		h.t.Fatal(err)
	}
	return g, m
}
