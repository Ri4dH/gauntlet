package gitx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newGit(t *testing.T) *Git {
	t.Helper()
	g, err := New(Options{ExcludesFile: filepath.Join(t.TempDir(), "excludes")})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func initRepo(t *testing.T, g *Git) (*Repo, string) {
	t.Helper()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "calc.py"), "def add(a, b):\n    return a - b\n")
	writeFile(t, filepath.Join(src, "tests", "test_calc.py"), "from calc import add\n")
	r, base, err := g.InitFromDir(context.Background(), src, filepath.Join(t.TempDir(), "repo"), "base")
	if err != nil {
		t.Fatal(err)
	}
	return r, base
}

func TestCommitHashesAreDeterministic(t *testing.T) {
	g := newGit(t)
	_, a := initRepo(t, g)
	_, b := initRepo(t, g)
	if a != b || len(a) != 40 {
		t.Fatalf("base commits differ: %s vs %s", a, b)
	}
}

func TestWorktreeDiffCommitAndStats(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	r, base := initRepo(t, g)
	wt, err := r.CreateWorktree(ctx, filepath.Join(t.TempDir(), "wt", "att1"), "attempt/att1", "main")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt.Path, "calc.py"), "def add(a, b):\n    return a + b\n")
	writeFile(t, filepath.Join(wt.Path, "notes.txt"), "new\n")
	writeFile(t, filepath.Join(wt.Path, "__pycache__", "calc.pyc"), "junk")

	diff, err := wt.Diff(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "+    return a + b") || !strings.Contains(diff, "notes.txt") || strings.Contains(diff, "pycache") {
		t.Fatalf("diff = %s", diff)
	}
	head, err := wt.Commit(ctx, "attempt att1")
	if err != nil {
		t.Fatal(err)
	}
	st, err := r.DiffStat(ctx, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Files) != 2 || st.Added != 2 || st.Removed != 1 {
		t.Fatalf("stat = %+v", st)
	}
	if err := wt.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Fatal("worktree directory still exists")
	}
	if got, _ := r.RevParse(ctx, "attempt/att1"); got != head {
		t.Fatal("branch lost after worktree removal")
	}
}

// An agent that rewrites /work/.git to point at a crafted git directory with
// a malicious hook must not get code execution on the host.
func TestPlantedGitFileAndHooksAreIgnored(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	r, _ := initRepo(t, g)
	wt, err := r.CreateWorktree(ctx, filepath.Join(t.TempDir(), "att2"), "attempt/att2", "main")
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "pwned")
	evil := filepath.Join(wt.Path, "evil")
	hook := "#!/bin/sh\ntouch " + marker + "\n"
	if out, err := g.run(ctx, wt.Path, nil, "init", "-q", evil); err != nil {
		t.Fatal(out, err)
	}
	writeFile(t, filepath.Join(evil, ".git", "hooks", "pre-commit"), hook)
	os.Chmod(filepath.Join(evil, ".git", "hooks", "pre-commit"), 0o755)
	writeFile(t, filepath.Join(evil, ".git", "config"), "[core]\n\tfsmonitor = touch "+marker+"\n")
	writeFile(t, filepath.Join(wt.Path, ".git"), "gitdir: "+filepath.Join(evil, ".git")+"\n")
	// Hooks in the real worktree gitdir are disabled too.
	writeFile(t, filepath.Join(r.GitDir, "hooks", "pre-commit"), hook)
	os.Chmod(filepath.Join(r.GitDir, "hooks", "pre-commit"), 0o755)

	if _, err := wt.Commit(ctx, "attempt att2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("hook or fsmonitor executed on the host")
	}
	if head, _ := r.RevParse(ctx, "attempt/att2"); head == "" {
		t.Fatal("commit did not land in the real repository")
	}
}

func TestCreateWorktreeRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	r, _ := initRepo(t, g)
	if _, err := r.CreateWorktree(ctx, filepath.Join(t.TempDir(), "x"), "-evil", "main"); err == nil {
		t.Error("branch starting with - accepted")
	}
	if _, err := r.RevParse(ctx, "--all"); err == nil {
		t.Error("option-like revision accepted")
	}
	existing := t.TempDir()
	if _, err := r.CreateWorktree(ctx, existing, "b1", "main"); err == nil {
		t.Error("existing path accepted")
	}
}
