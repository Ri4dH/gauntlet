package season

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gauntlet/internal/config"
	"gauntlet/internal/judge"
)

func season0(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "seasons", "season0"))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFixtureServesPatchesSafely(t *testing.T) {
	f := NewFixture(filepath.Join(season0(t), "reference"))
	p, ok := f.Patch("T01", false)
	if !ok || !strings.Contains(p, "tally/commands/add.py") {
		t.Fatalf("T01 patch missing: %v", ok)
	}
	if s, ok := f.Patch("T01", true); !ok || s == p {
		t.Fatal("sloppy T01 patch missing or identical")
	}
	if _, ok := f.Patch("T02", true); ok {
		t.Error("T02 has no sloppy patch")
	}
	for _, bad := range []string{"../T01", "t01", "", "T01/../../x"} {
		if _, ok := f.Patch(bad, false); ok {
			t.Errorf("Patch(%q) served something", bad)
		}
	}
}

func TestFixtureServesClaimTests(t *testing.T) {
	dir := season0(t)
	f := NewFixture(filepath.Join(dir, "reference")).WithClaims(filepath.Join(dir, "hidden"))
	if test, ok := f.ClaimTest("T01"); !ok || !strings.Contains(test, "def test_") {
		t.Fatalf("T01 claim test missing: %v", ok)
	}
	if _, ok := f.ClaimTest("T02"); ok {
		t.Error("T02 has no sloppy patch, so no claim test")
	}
	for _, bad := range []string{"../T01", "T01/../../x", ""} {
		if _, ok := f.ClaimTest(bad); ok {
			t.Errorf("ClaimTest(%q) served something", bad)
		}
	}
	if _, ok := NewFixture(filepath.Join(dir, "reference")).ClaimTest("T01"); ok {
		t.Error("a fixture without a hidden dir served a claim test")
	}
}

func TestSchemaFailureStopsEarly(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "season.yaml"), []byte("name: x\nbogus: 1\n"), 0o644)
	r, err := Validate(context.Background(), dir, "season.yaml", ValidateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.OK() || len(r.Checks) != 1 || !strings.Contains(r.Checks[0].Problems[0], "bogus") {
		t.Fatalf("report = %+v", r)
	}
}

func TestSeason0SchemaAndIsolation(t *testing.T) {
	v := &validator{dir: season0(t), report: &Report{}, ticketN: map[string]int{}}
	if !v.loadSchema("season.yaml") {
		t.Fatalf("schema: %+v", v.report.Checks)
	}
	if len(v.sloppy) < 5 {
		t.Fatalf("sloppy patches = %v", v.sloppy)
	}
	v.checkIsolation()
	if c := v.report.Checks[len(v.report.Checks)-1]; !c.OK() {
		t.Fatalf("isolation: %v", c.Problems)
	}
	fake := &validator{dir: season0(t), report: &Report{}, ticketN: map[string]int{}}
	if !fake.loadSchema("season0.fake.yaml") {
		t.Fatalf("fake config: %+v", fake.report.Checks)
	}
}

func TestIsolationCatchesSymlinksAndForbiddenFiles(t *testing.T) {
	src := season0(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "season.yaml"), mustRead(t, filepath.Join(src, "season.yaml")), 0o644)
	os.MkdirAll(filepath.Join(dir, "project", "pkg"), 0o755)
	os.Symlink(filepath.Join(src, "hidden"), filepath.Join(dir, "project", "peek"))
	os.WriteFile(filepath.Join(dir, "project", "pkg", "conftest.py"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(dir, "hidden", "T01", "__pycache__"), 0o755)
	v := &validator{dir: dir, report: &Report{}, ticketN: map[string]int{}}
	s, err := config.LoadSeason(filepath.Join(dir, "season.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	v.s = s
	v.checkIsolation()
	got := strings.Join(v.report.Checks[0].Problems, "\n")
	for _, want := range []string{"peek is a symlink", "pkg/conftest.py is a forbidden file", "__pycache__"} {
		if !strings.Contains(got, want) {
			t.Errorf("isolation problems lack %q:\n%s", want, got)
		}
	}
}

func TestCountProblems(t *testing.T) {
	rep := &judge.Report{}
	for _, id := range []string{"a1", "a2", "a3", "a4", "a5", "a5[x]", "a5[y]"} {
		rep.Cases = append(rep.Cases, judge.TestCase{ID: "tests/T01/acceptance/test_a.py::" + id})
	}
	for _, id := range []string{"e1", "e2"} {
		rep.Cases = append(rep.Cases, judge.TestCase{ID: "tests/T01/edge/test_e.py::" + id})
	}
	got := countProblems(rep, []string{"T00", "T01"}, "T01")
	if len(got) != 2 || !strings.Contains(got[0], "T00") || !strings.Contains(got[1], "2 edge tests") {
		t.Fatalf("problems = %v", got)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
