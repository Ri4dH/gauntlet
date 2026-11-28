package gitx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func commitFile(t *testing.T, r *Repo, branch, path, content, msg string) string {
	t.Helper()
	ctx := context.Background()
	if _, err := r.Git(ctx, "checkout", "-q", branch); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(r.Dir, path), []byte(content), 0o644)
	if _, err := r.Git(ctx, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Git(ctx, "commit", "-q", "-m", msg); err != nil {
		t.Fatal(err)
	}
	head, _ := r.RevParse(ctx, "HEAD")
	return head
}

func TestCloneFetchPushReplay(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("one\n"), 0o644)
	user, base, err := g.InitFromDir(ctx, src, filepath.Join(t.TempDir(), "user"), "base")
	if err != nil {
		t.Fatal(err)
	}
	clone, err := g.Clone(ctx, user.Dir, filepath.Join(t.TempDir(), "clone"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := clone.Fetch(ctx, "main"); err != nil || got != base {
		t.Fatalf("fetch = %s %v, want %s", got, err, base)
	}
	if _, err := g.Clone(ctx, t.TempDir(), filepath.Join(t.TempDir(), "x")); err == nil {
		t.Error("cloning a non-repository must fail")
	}

	// Integration work in the clone: two commits on top of base.
	clone.Git(ctx, "branch", "integration", base)
	c1 := commitFile(t, clone, "integration", "b.txt", "agent\n", "W1: b\n\nGauntlet-Ticket: W1")
	commitFile(t, clone, "integration", "c.txt", "agent\n", "W2: c")

	// Pushing creates the branch, never updates it.
	if err := clone.PushNewBranch(ctx, c1, "gauntlet/W1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := user.RevParse(ctx, "gauntlet/W1"); got != c1 {
		t.Errorf("user's gauntlet/W1 = %s", got)
	}
	if err := clone.PushNewBranch(ctx, base, "gauntlet/W1"); !errors.Is(err, ErrBranchExists) {
		t.Errorf("second push: %v", err)
	}
	for _, bad := range []string{"-x", "a..b", "a b", "refs/../x", ""} {
		if err := clone.PushNewBranch(ctx, c1, bad); err == nil {
			t.Errorf("push to %q accepted", bad)
		}
	}

	// The user moves main: the integration commits replay onto it.
	newBase := commitFile(t, user, "main", "a.txt", "two\n", "user change")
	if got, _ := clone.Fetch(ctx, "main"); got != newBase {
		t.Fatalf("fetch after the user's commit = %s", got)
	}
	tip, conflicts, err := clone.Replay(ctx, "integration", base, newBase)
	if err != nil || len(conflicts) > 0 {
		t.Fatalf("replay: %v %v", conflicts, err)
	}
	commits, _ := clone.FirstParentRange(ctx, newBase, tip)
	if len(commits) != 2 {
		t.Fatalf("%d replayed commits", len(commits))
	}
	if tr, _ := clone.Trailers(ctx, commits[0]); tr["Gauntlet-Ticket"] != "W1" {
		t.Errorf("trailers lost in replay: %v", tr)
	}
	if b, ok, _ := clone.FileAt(ctx, tip, "a.txt"); !ok || string(b) != "two\n" {
		t.Errorf("replayed tip misses the user's change: %q", b)
	}

	// A conflicting base change is reported, not applied.
	clone.UpdateBranch(ctx, "integration", tip, "")
	conflict := commitFile(t, user, "main", "b.txt", "user\n", "user b")
	clone.Fetch(ctx, "main")
	_, conflicts, err = clone.Replay(ctx, "integration", newBase, conflict)
	if err != nil || len(conflicts) != 1 || !strings.Contains(conflicts[0], "b.txt") {
		t.Errorf("conflicts = %v %v", conflicts, err)
	}
}
