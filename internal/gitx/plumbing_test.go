package gitx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// commitOn makes a commit on top of parent with files replaced as given.
func commitOn(t *testing.T, r *Repo, parent, branch string, files map[string]string) string {
	t.Helper()
	ctx := context.Background()
	wt, err := r.CreateWorktree(ctx, filepath.Join(t.TempDir(), branch), branch, parent)
	if err != nil {
		t.Fatal(err)
	}
	for p, c := range files {
		writeFile(t, filepath.Join(wt.Path, p), c)
	}
	head, err := wt.Commit(ctx, branch)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

func TestMergeTreeCommitTreeAndTrailers(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	r, base := initRepo(t, g)
	a := commitOn(t, r, base, "a", map[string]string{"a.txt": "a\n"})
	b := commitOn(t, r, base, "b", map[string]string{"b.txt": "b\n"})
	c := commitOn(t, r, base, "c", map[string]string{"calc.py": "conflict A\n"})
	d := commitOn(t, r, base, "d", map[string]string{"calc.py": "conflict B\n"})

	// Squash-merge a onto main.
	m, err := r.MergeTree(ctx, base, base, a)
	if err != nil || len(m.Conflicts) != 0 {
		t.Fatalf("merge a: %+v %v", m, err)
	}
	msg := "T01: a\n\nGauntlet-Attempt: att-a\nGauntlet-Agent: agent1\nGauntlet-Ticket: T01\n"
	main1, err := r.CommitTree(ctx, m.Tree, base, msg)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.UpdateBranch(ctx, "main", main1, base); err != nil {
		t.Fatal(err)
	}
	if err := r.UpdateBranch(ctx, "main", main1, base); err == nil {
		t.Fatal("stale compare-and-swap succeeded")
	}
	tr, err := r.Trailers(ctx, main1)
	if err != nil || tr["Gauntlet-Attempt"] != "att-a" || tr["Gauntlet-Ticket"] != "T01" {
		t.Fatalf("trailers = %v, %v", tr, err)
	}

	// b was based on the old main: it still merges cleanly on the new one.
	m2, err := r.MergeTree(ctx, base, main1, b)
	if err != nil || len(m2.Conflicts) != 0 {
		t.Fatalf("merge b: %+v %v", m2, err)
	}
	main2, _ := r.CommitTree(ctx, m2.Tree, main1, "T02: b\n")
	if got, _ := r.FirstParentRange(ctx, base, main2); len(got) != 2 || got[0] != main1 || got[1] != main2 {
		t.Fatalf("range = %v", got)
	}

	// c and d both rewrite calc.py.
	mc, _ := r.MergeTree(ctx, base, base, c)
	mainC, _ := r.CommitTree(ctx, mc.Tree, base, "c\n")
	md, err := r.MergeTree(ctx, base, mainC, d)
	if err != nil || len(md.Conflicts) != 1 || md.Conflicts[0] != "calc.py" {
		t.Fatalf("conflict: %+v %v", md, err)
	}

	// Export and inspect.
	dir := filepath.Join(t.TempDir(), "export")
	if err := r.Export(ctx, m2.Tree, dir); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"a.txt", "b.txt", "calc.py", "tests/test_calc.py"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("export lacks %s", f)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Error("export contains .git")
	}

	ch, err := r.Changes(ctx, base, main2)
	if err != nil || len(ch) != 2 || ch[0].Status != 'A' || ch[0].Path != "a.txt" {
		t.Fatalf("changes = %+v %v", ch, err)
	}
	if b, _ := r.Blob(ctx, ch[0].NewBlob); string(b) != "a\n" {
		t.Errorf("blob = %q", b)
	}
	if got, ok, _ := r.FileAt(ctx, main2, "calc.py"); !ok || !strings.Contains(string(got), "def add") {
		t.Errorf("FileAt = %q %v", got, ok)
	}
	if _, ok, _ := r.FileAt(ctx, base, "a.txt"); ok {
		t.Error("FileAt found a missing file")
	}
}

func TestWorktreeRebaseLeavesConflictMarkers(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	r, base := initRepo(t, g)
	other := commitOn(t, r, base, "other", map[string]string{"calc.py": "def add(a, b):\n    return b + a\n"})
	if err := r.UpdateBranch(ctx, "main", other, base); err != nil {
		t.Fatal(err)
	}
	wt, err := r.CreateWorktree(ctx, filepath.Join(t.TempDir(), "att"), "attempt/x", base)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt.Path, "calc.py"), "def add(a, b):\n    return a + b\n")
	writeFile(t, filepath.Join(wt.Path, "extra.py"), "x = 1\n")
	conflicts, err := wt.Rebase(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(conflicts) != 1 || conflicts[0] != "calc.py" || wt.Base != other {
		t.Fatalf("conflicts = %v base = %s", conflicts, wt.Base)
	}
	data, _ := os.ReadFile(filepath.Join(wt.Path, "calc.py"))
	if !strings.Contains(string(data), "<<<<<<<") || !strings.Contains(string(data), "return a + b") {
		t.Fatalf("no conflict markers:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "extra.py")); err != nil {
		t.Fatal("non-conflicting change lost")
	}
	// After resolving, the diff is against the new base.
	writeFile(t, filepath.Join(wt.Path, "calc.py"), "def add(a, b):\n    return a + b\n")
	diff, err := wt.Diff(ctx)
	if err != nil || !strings.Contains(diff, "-    return b + a") || !strings.Contains(diff, "extra.py") {
		t.Fatalf("diff after resolution:\n%s %v", diff, err)
	}
}

func TestApplyPatch(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	r, base := initRepo(t, g)
	head := commitOn(t, r, base, "fix", map[string]string{"calc.py": "def add(a, b):\n    return a + b\n", "new.txt": "n\n"})
	patch, err := r.Diff(ctx, base, head)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := r.ApplyPatch(ctx, base, patch, "apply")
	if err != nil {
		t.Fatal(err)
	}
	t1, _ := r.TreeOf(ctx, applied)
	t2, _ := r.TreeOf(ctx, head)
	if t1 != t2 {
		t.Fatal("applied tree differs from the original commit's tree")
	}
	if _, err := r.ApplyPatch(ctx, applied, patch, "again"); err == nil {
		t.Fatal("re-applying the same patch should fail")
	}
}

func TestWorktreeApplyIsAtomic(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	r, base := initRepo(t, g)
	head := commitOn(t, r, base, "fix2", map[string]string{"calc.py": "def add(a, b):\n    return a + b\n", "new.txt": "n\n"})
	patch, err := r.Diff(ctx, base, head)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.CreateWorktree(ctx, filepath.Join(t.TempDir(), "wt"), "apply-wt", base)
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Apply(ctx, patch); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(wt.Path, "new.txt")); string(b) != "n\n" {
		t.Fatalf("new.txt = %q", b)
	}
	// Applying again fails and leaves the files as they were.
	if err := wt.Apply(ctx, patch); err == nil {
		t.Fatal("re-applying the same patch should fail")
	}
	if b, _ := os.ReadFile(filepath.Join(wt.Path, "calc.py")); string(b) != "def add(a, b):\n    return a + b\n" {
		t.Fatalf("calc.py = %q", b)
	}
}

func TestLiveDiffLeavesTheIndexAlone(t *testing.T) {
	ctx := context.Background()
	repo, base := initRepo(t, newGit(t))
	wt, err := repo.CreateWorktree(ctx, filepath.Join(t.TempDir(), "wt"), "live", base)
	if err != nil {
		t.Fatal(err)
	}
	indexBefore, _ := os.ReadFile(filepath.Join(wt.GitDir, "index"))
	os.WriteFile(filepath.Join(wt.Path, "new.txt"), []byte("hello\n"), 0o644)
	d, err := repo.LiveDiff(ctx, wt.Path, base)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d, "+hello") || !strings.Contains(d, "new.txt") {
		t.Fatalf("live diff = %q", d)
	}
	if indexAfter, _ := os.ReadFile(filepath.Join(wt.GitDir, "index")); string(indexAfter) != string(indexBefore) {
		t.Error("LiveDiff changed the worktree's index")
	}
}

func TestPatchApplies(t *testing.T) {
	ctx := context.Background()
	repo, base := initRepo(t, newGit(t))
	good := "--- a/calc.py\n+++ b/calc.py\n@@ -1,2 +1,2 @@\n def add(a, b):\n-    return a - b\n+    return a + b\n"
	bad := "--- a/calc.py\n+++ b/calc.py\n@@ -1,2 +1,2 @@\n def add(a, b):\n-    return a * b\n+    return a + b\n"
	if ok, err := repo.PatchApplies(ctx, base, good); err != nil || !ok {
		t.Fatalf("good patch: %v %v", ok, err)
	}
	if ok, err := repo.PatchApplies(ctx, base, bad); err != nil || ok {
		t.Fatalf("mismatched patch: %v %v", ok, err)
	}
}
