package gitx

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Worktree is an agent worktree. GitDir is recorded at creation time and is
// always passed explicitly, so the agent-writable .git file is never read.
type Worktree struct {
	repo   *Repo
	Path   string
	GitDir string
	Branch string
	Base   string
}

var branchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

// CreateWorktree checks out a new branch at base into path. path must not
// exist yet.
func (r *Repo) CreateWorktree(ctx context.Context, path, branch, base string) (*Worktree, error) {
	if !branchRe.MatchString(branch) || strings.Contains(branch, "..") {
		return nil, fmt.Errorf("invalid branch name %q", branch)
	}
	baseCommit, err := r.RevParse(ctx, base)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(abs); err == nil {
		return nil, fmt.Errorf("worktree path %s already exists", abs)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, err
	}
	if _, err := r.Git(ctx, "worktree", "add", "-q", "-b", branch, abs, baseCommit); err != nil {
		return nil, err
	}
	gitDir, err := r.worktreeGitDir(abs)
	if err != nil {
		return nil, err
	}
	return &Worktree{repo: r, Path: abs, GitDir: gitDir, Branch: branch, Base: baseCommit}, nil
}

// worktreeGitDir reads the gitdir pointer that git just wrote and checks it
// lies inside the repository's own .git/worktrees directory.
func (r *Repo) worktreeGitDir(path string) (string, error) {
	data, err := os.ReadFile(filepath.Join(path, ".git"))
	if err != nil {
		return "", fmt.Errorf("read worktree .git file: %w", err)
	}
	gd, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok {
		return "", fmt.Errorf("unexpected worktree .git file in %s", path)
	}
	gd = filepath.Clean(gd)
	root, err := filepath.EvalSymlinks(filepath.Join(r.GitDir, "worktrees"))
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(gd)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(real, root+string(filepath.Separator)) {
		return "", fmt.Errorf("worktree gitdir %s is outside %s", gd, root)
	}
	return real, nil
}

// git runs a command against the worktree with explicit git and work dirs.
func (w *Worktree) git(ctx context.Context, args ...string) (string, error) {
	return w.repo.g.run(ctx, w.Path, nil, append([]string{"--git-dir=" + w.GitDir, "--work-tree=" + w.Path}, args...)...)
}

// GitFile returns the original content of the worktree's .git pointer file,
// so it can be restored if an agent overwrote it.
func (w *Worktree) GitFile() string { return "gitdir: " + w.GitDir + "\n" }

// sanitize restores the worktree's .git pointer file and deletes any nested
// .git entries (nested repositories are not allowed in an attempt and would
// otherwise break staging). It never follows symlinks.
func (w *Worktree) sanitize() error {
	if err := os.RemoveAll(filepath.Join(w.Path, ".git")); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(w.Path, ".git"), []byte(w.GitFile()), 0o644); err != nil {
		return err
	}
	rootGit := filepath.Join(w.Path, ".git")
	var nested []string
	err := filepath.WalkDir(w.Path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" && p != rootGit {
			nested = append(nested, p)
			if d.IsDir() {
				return filepath.SkipDir
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, p := range nested {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	return nil
}

// stage sanitizes the worktree and stages every change, including new files.
func (w *Worktree) stage(ctx context.Context) error {
	if err := w.sanitize(); err != nil {
		return fmt.Errorf("sanitize worktree: %w", err)
	}
	_, err := w.git(ctx, "add", "-A", "--", ".")
	return err
}

// Diff stages every change (including new files) in the worktree's own
// index and returns the diff against the base commit.
func (w *Worktree) Diff(ctx context.Context) (string, error) {
	if err := w.stage(ctx); err != nil {
		return "", err
	}
	return w.git(ctx, "diff", "--cached", "--no-color", "--no-ext-diff", "--binary", w.Base, "--")
}

// Commit stages everything and commits it (an empty commit if nothing
// changed), returning the new HEAD.
func (w *Worktree) Commit(ctx context.Context, message string) (string, error) {
	if err := w.stage(ctx); err != nil {
		return "", err
	}
	if _, err := w.git(ctx, "commit", "-q", "--allow-empty", "--no-verify", "-m", message); err != nil {
		return "", err
	}
	out, err := w.git(ctx, "rev-parse", "HEAD")
	return strings.TrimSpace(out), err
}

// Remove deletes the worktree directory and its git metadata (the branch
// stays, so the commit remains reachable).
func (w *Worktree) Remove(ctx context.Context) error {
	if _, err := w.repo.Git(ctx, "worktree", "remove", "--force", w.Path); err != nil {
		if rmErr := os.RemoveAll(w.Path); rmErr != nil {
			return fmt.Errorf("remove worktree %s: %w (and %v)", w.Path, err, rmErr)
		}
		if _, err := w.repo.Git(ctx, "worktree", "prune"); err != nil {
			return err
		}
	}
	return nil
}

// copyTree copies regular files and directories from src to dst, rejecting
// symlinks and skipping .git.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir() && d.Name() == ".git":
			return filepath.SkipDir
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			return fmt.Errorf("refusing to copy symlink %s", p)
		case !d.Type().IsRegular():
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, info.Mode().Perm()|0o200)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}

// Rebase moves the attempt's changes onto another commit: the worktree
// branch is reset to onto and the attempt's diff is re-applied with a
// three-way merge. Conflicting files are left with conflict markers (for the
// author's conflict-resolution turn) and returned. Base becomes onto.
func (w *Worktree) Rebase(ctx context.Context, onto string) ([]string, error) {
	head, err := w.Commit(ctx, "pre-rebase snapshot")
	if err != nil {
		return nil, err
	}
	ontoCommit, err := w.repo.RevParse(ctx, onto)
	if err != nil {
		return nil, err
	}
	patch, err := w.repo.Diff(ctx, w.Base, head)
	if err != nil {
		return nil, err
	}
	if _, err := w.git(ctx, "reset", "-q", "--hard", ontoCommit); err != nil {
		return nil, err
	}
	w.Base = ontoCommit
	if strings.TrimSpace(patch) == "" {
		return nil, nil
	}
	_, applyErr := w.repo.g.run(ctx, w.Path, []byte(patch), "--git-dir="+w.GitDir, "--work-tree="+w.Path,
		"apply", "--3way", "--whitespace=nowarn", "-")
	if applyErr == nil {
		return nil, nil
	}
	out, err := w.git(ctx, "diff", "--name-only", "-z", "--diff-filter=U")
	if err != nil {
		return nil, err
	}
	var conflicts []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			conflicts = append(conflicts, p)
		}
	}
	if len(conflicts) == 0 {
		return nil, fmt.Errorf("rebase onto %s: %w", ontoCommit, applyErr)
	}
	// Clear the unmerged index entries; the files keep their markers.
	if _, err := w.git(ctx, "reset", "-q"); err != nil {
		return nil, err
	}
	return conflicts, nil
}

// Apply applies a unified diff to the worktree's files (not its index). It
// is atomic: on any failure nothing is changed and the error is returned.
func (w *Worktree) Apply(ctx context.Context, patch string) error {
	if strings.TrimSpace(patch) == "" {
		return nil
	}
	if err := w.sanitize(); err != nil {
		return fmt.Errorf("sanitize worktree: %w", err)
	}
	_, err := w.repo.g.run(ctx, w.Path, []byte(patch), "--git-dir="+w.GitDir, "--work-tree="+w.Path,
		"apply", "--whitespace=nowarn", "-")
	return err
}

// LiveDiff returns the uncommitted changes of the worktree at path against
// base, including new files, without touching the worktree's own index: it
// stages into a temporary index file. It is safe to call while an attempt
// runs in the worktree (for the UI's live diff).
func (r *Repo) LiveDiff(ctx context.Context, path, base string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	gitDir, err := r.worktreeGitDir(abs)
	if err != nil {
		return "", err
	}
	baseCommit, err := r.RevParse(ctx, base)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp("", "gauntlet-index-*")
	if err != nil {
		return "", err
	}
	tmp.Close()
	os.Remove(tmp.Name()) // git creates it; an empty file is not a valid index
	defer os.Remove(tmp.Name())
	env := []string{"GIT_INDEX_FILE=" + tmp.Name()}
	args := []string{"--git-dir=" + gitDir, "--work-tree=" + abs}
	for _, cmd := range [][]string{{"read-tree", baseCommit}, {"add", "-A", "--", "."}} {
		if _, err := r.g.runEnv(ctx, abs, nil, env, append(append([]string(nil), args...), cmd...)...); err != nil {
			return "", err
		}
	}
	return r.g.runEnv(ctx, abs, nil, env, append(args, "diff", "--cached", "--no-color", "--no-ext-diff", "--binary", baseCommit, "--")...)
}
