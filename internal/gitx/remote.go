package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Workspace mode works in a clone of the user's repository and writes back
// only new branches (docs/workspace.md, "Repo safety").

// ErrBranchExists is returned when pushing a branch the remote already has.
var ErrBranchExists = errors.New("the branch already exists in the user's repository")

// ValidBranch reports whether name is a safe branch name (a conservative
// subset of git's ref-name rules).
func ValidBranch(name string) bool {
	if name == "" || len(name) > 200 || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") ||
		strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".lock") || strings.Contains(name, "..") ||
		strings.Contains(name, "//") || strings.Contains(name, "@{") {
		return false
	}
	for _, r := range name {
		if r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) {
			return false
		}
	}
	return true
}

// Clone clones the repository at src (a local path) into dst with
// --no-hardlinks, so nothing in the user's object store is shared. The
// clone's origin is src. Hooks of src never run (core.hooksPath is
// disabled for every command, including the receiving side of a push).
func (g *Git) Clone(ctx context.Context, src, dst string) (*Repo, error) {
	abs, err := filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(abs); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", src)
	}
	if _, err := g.run(ctx, abs, nil, "ls-remote", "--heads", abs); err != nil {
		return nil, fmt.Errorf("%s is not a git repository: %w", src, err)
	}
	if _, err := g.run(ctx, filepath.Dir(dst), nil, "clone", "--no-hardlinks", "--quiet", "--", abs, dst); err != nil {
		return nil, err
	}
	return g.Open(dst)
}

// Fetch updates refs/remotes/origin/<branch> from origin and returns its commit.
func (r *Repo) Fetch(ctx context.Context, branch string) (string, error) {
	if !ValidBranch(branch) {
		return "", fmt.Errorf("invalid branch %q", branch)
	}
	if _, err := r.Git(ctx, "fetch", "--quiet", "--no-tags", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch); err != nil {
		return "", err
	}
	return r.RevParse(ctx, "refs/remotes/origin/"+branch)
}

// PushNewBranch creates branch on origin at commit. It never updates an
// existing branch: if origin has it, it returns ErrBranchExists.
func (r *Repo) PushNewBranch(ctx context.Context, commit, branch string) error {
	if !ValidBranch(branch) || !isHex(commit) {
		return fmt.Errorf("invalid push of %q to %q", commit, branch)
	}
	out, err := r.Git(ctx, "ls-remote", "--heads", "origin", "refs/heads/"+branch)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "" {
		return ErrBranchExists
	}
	// No "+" and no --force: a concurrent creation makes this fail too.
	_, err = r.Git(ctx, "push", "--quiet", "--no-verify", "origin", commit+":refs/heads/"+branch)
	return err
}

// Replay re-applies the first-parent commits of branch since base onto
// onto, one tree merge each, and returns the new tip. conflicts lists the
// files of the first commit that does not apply; the branch is then left
// alone. Commit messages are kept.
func (r *Repo) Replay(ctx context.Context, branch, base, onto string) (tip string, conflicts []string, err error) {
	head, err := r.RevParse(ctx, branch)
	if err != nil {
		return "", nil, err
	}
	commits, err := r.FirstParentRange(ctx, base, head)
	if err != nil {
		return "", nil, err
	}
	tip = onto
	for _, c := range commits {
		parent, err := r.RevParse(ctx, c+"^")
		if err != nil {
			return "", nil, err
		}
		m, err := r.MergeTree(ctx, parent, tip, c)
		if err != nil {
			return "", nil, err
		}
		if len(m.Conflicts) > 0 {
			return "", m.Conflicts, nil
		}
		msg, err := r.Git(ctx, "log", "-1", "--format=%B", c)
		if err != nil {
			return "", nil, err
		}
		if tip, err = r.CommitTree(ctx, m.Tree, tip, strings.TrimRight(msg, "\n")+"\n"); err != nil {
			return "", nil, err
		}
	}
	return tip, nil, nil
}
