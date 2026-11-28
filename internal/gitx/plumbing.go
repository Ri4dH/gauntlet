package gitx

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The merge queue works on plumbing commands only, so the season repo never
// needs a checked-out working tree. Requires git >= 2.40 (merge-tree
// --write-tree with --merge-base).

// Change is one entry of a raw diff.
type Change struct {
	Status  byte // 'A', 'M', 'D' or 'T' (type change)
	Path    string
	OldMode string
	NewMode string
	OldBlob string
	NewBlob string
}

// IsSymlink reports whether the new side is a symlink.
func (c Change) IsSymlink() bool { return c.NewMode == "120000" }

// Changes lists file changes between two commits (renames disabled).
func (r *Repo) Changes(ctx context.Context, base, head string) ([]Change, error) {
	out, err := r.Git(ctx, "diff", "--raw", "-z", "--no-renames", "--no-ext-diff", base, head, "--")
	if err != nil {
		return nil, err
	}
	var changes []Change
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 || meta[4] == "" {
			return nil, fmt.Errorf("unexpected raw diff entry %q", fields[i])
		}
		changes = append(changes, Change{Status: meta[4][0], Path: fields[i+1],
			OldMode: meta[0], NewMode: meta[1], OldBlob: meta[2], NewBlob: meta[3]})
	}
	return changes, nil
}

// Blob returns the content of a blob.
func (r *Repo) Blob(ctx context.Context, id string) ([]byte, error) {
	if !isHex(id) {
		return nil, fmt.Errorf("invalid blob id %q", id)
	}
	out, err := r.Git(ctx, "cat-file", "blob", id)
	return []byte(out), err
}

// BlobSize returns the size of a blob in bytes.
func (r *Repo) BlobSize(ctx context.Context, id string) (int64, error) {
	if !isHex(id) {
		return 0, fmt.Errorf("invalid blob id %q", id)
	}
	out, err := r.Git(ctx, "cat-file", "-s", id)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(out), 10, 64)
}

// FileAt returns a file's content at a commit, or ok=false if it is absent.
func (r *Repo) FileAt(ctx context.Context, commit, path string) ([]byte, bool, error) {
	out, err := r.Git(ctx, "ls-tree", "-z", commit, "--", path)
	if err != nil {
		return nil, false, err
	}
	meta, _, found := strings.Cut(strings.TrimSuffix(out, "\x00"), "\t")
	f := strings.Fields(meta)
	if !found || len(f) != 3 || f[1] != "blob" {
		return nil, false, nil
	}
	b, err := r.Blob(ctx, f[2])
	return b, err == nil, err
}

// MergeResult is the outcome of a three-way tree merge.
type MergeResult struct {
	Tree      string
	Conflicts []string
}

// MergeTree merges the changes base..theirs onto ours without touching any
// working tree. Conflicting paths are returned instead of an error.
func (r *Repo) MergeTree(ctx context.Context, base, ours, theirs string) (MergeResult, error) {
	out, err := r.Git(ctx, "merge-tree", "--write-tree", "--no-messages", "--name-only", "-z",
		"--merge-base="+base, ours, theirs)
	var ge *Error
	if err != nil && !(errors.As(err, &ge) && ge.Code == 1) {
		return MergeResult{}, err
	}
	parts := strings.Split(strings.TrimRight(out, "\x00"), "\x00")
	res := MergeResult{Tree: strings.TrimSpace(parts[0])}
	if !isHex(res.Tree) {
		return MergeResult{}, fmt.Errorf("merge-tree returned no tree: %q", out)
	}
	if err != nil { // exit code 1: conflicts follow the tree id
		seen := map[string]bool{}
		for _, p := range parts[1:] {
			if p != "" && !seen[p] {
				seen[p] = true
				res.Conflicts = append(res.Conflicts, p)
			}
		}
		if len(res.Conflicts) == 0 {
			res.Conflicts = []string{"(unknown)"}
		}
	}
	return res, nil
}

// TreeOf returns the tree of a commit.
func (r *Repo) TreeOf(ctx context.Context, commit string) (string, error) {
	return r.RevParse(ctx, commit+"^{tree}")
}

// CommitTree creates a commit for tree with one parent and returns it.
func (r *Repo) CommitTree(ctx context.Context, tree, parent, message string) (string, error) {
	out, err := r.g.run(ctx, r.Dir, []byte(message), "--git-dir="+r.GitDir, "commit-tree", tree, "-p", parent, "-F", "-")
	return strings.TrimSpace(out), err
}

// UpdateBranch moves a branch from old to new atomically (fails if the
// branch no longer points at old).
func (r *Repo) UpdateBranch(ctx context.Context, branch, newCommit, oldCommit string) error {
	if !branchRe.MatchString(branch) {
		return fmt.Errorf("invalid branch %q", branch)
	}
	_, err := r.Git(ctx, "update-ref", "refs/heads/"+branch, newCommit, oldCommit)
	return err
}

// FirstParentRange lists the commits in (good, bad] along first parents,
// oldest first.
func (r *Repo) FirstParentRange(ctx context.Context, good, bad string) ([]string, error) {
	out, err := r.Git(ctx, "rev-list", "--reverse", "--first-parent", good+".."+bad)
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

// Trailers returns the "Key: value" trailer lines of a commit message.
func (r *Repo) Trailers(ctx context.Context, commit string) (map[string]string, error) {
	out, err := r.Git(ctx, "log", "-1", "--format=%(trailers:only,unfold)", commit)
	if err != nil {
		return nil, err
	}
	t := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			t[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return t, nil
}

// Export writes the tree of a commit or tree id into dir (which must not
// exist), without any git metadata. Unsafe entries are rejected.
func (r *Repo) Export(ctx context.Context, treeish, dir string) error {
	if strings.HasPrefix(treeish, "-") {
		return fmt.Errorf("invalid tree %q", treeish)
	}
	out, err := r.Git(ctx, "archive", "--format=tar", treeish)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return extractTar(strings.NewReader(out), dir)
}

func extractTar(rd io.Reader, dir string) error {
	tr := tar.NewReader(rd)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		name := filepath.Clean(filepath.FromSlash(h.Name))
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return fmt.Errorf("archive entry %q escapes the export directory", h.Name)
		}
		target := filepath.Join(dir, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode&0o755)|0o644)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// Only relative links that stay inside the tree are materialized.
			link := filepath.Clean(filepath.Join(filepath.Dir(name), h.Linkname))
			if filepath.IsAbs(h.Linkname) || link == ".." || strings.HasPrefix(link, ".."+string(filepath.Separator)) {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(h.Linkname, target); err != nil {
				return err
			}
		}
	}
}

func isHex(s string) bool {
	if len(s) < 4 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// ApplyPatch applies a unified diff on top of a commit, without touching any
// working tree (a temporary index is used), and returns the new commit.
func (r *Repo) ApplyPatch(ctx context.Context, base, patch, message string) (string, error) {
	idx, err := os.CreateTemp("", "gauntlet-index-*")
	if err != nil {
		return "", err
	}
	idx.Close()
	os.Remove(idx.Name()) // git creates it; it must not be an empty file
	defer os.Remove(idx.Name())
	env := []string{"GIT_INDEX_FILE=" + idx.Name()}
	gd := "--git-dir=" + r.GitDir
	if _, err := r.g.runEnv(ctx, r.Dir, nil, env, gd, "read-tree", base); err != nil {
		return "", err
	}
	if _, err := r.g.runEnv(ctx, r.Dir, []byte(patch), env, gd, "apply", "--cached", "--whitespace=nowarn", "-"); err != nil {
		return "", fmt.Errorf("apply patch: %w", err)
	}
	tree, err := r.g.runEnv(ctx, r.Dir, nil, env, gd, "write-tree")
	if err != nil {
		return "", err
	}
	return r.CommitTree(ctx, strings.TrimSpace(tree), base, message)
}

// PatchApplies reports whether a unified diff applies cleanly on top of a
// commit. Nothing is written: the check runs against a temporary index.
func (r *Repo) PatchApplies(ctx context.Context, base, patch string) (bool, error) {
	idx, err := os.CreateTemp("", "gauntlet-index-*")
	if err != nil {
		return false, err
	}
	idx.Close()
	os.Remove(idx.Name())
	defer os.Remove(idx.Name())
	env := []string{"GIT_INDEX_FILE=" + idx.Name()}
	gd := "--git-dir=" + r.GitDir
	if _, err := r.g.runEnv(ctx, r.Dir, nil, env, gd, "read-tree", base); err != nil {
		return false, err
	}
	_, err = r.g.runEnv(ctx, r.Dir, []byte(patch), env, gd, "apply", "--cached", "--check", "--whitespace=nowarn", "-")
	var gerr *Error
	if errors.As(err, &gerr) {
		return false, nil // the patch does not apply
	}
	return err == nil, err
}
