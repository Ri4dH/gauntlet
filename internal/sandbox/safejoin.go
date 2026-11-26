// Package sandbox runs agent and judge containers. This file holds SafeJoin,
// the single path validator used everywhere a path comes from an agent, a
// config file or a ticket.
package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrUnsafePath is returned (wrapped) by SafeJoin for any rejected path.
var ErrUnsafePath = errors.New("unsafe path")

// SafeJoin joins rel onto root and guarantees the result stays inside root.
//
// It rejects empty paths, NUL bytes, absolute paths, ".." segments that
// escape root, and any existing path component that is a symlink resolving
// outside root. Paths that do not exist yet are allowed as long as their
// existing prefix is safe. The returned path is absolute and is rooted at the
// symlink-resolved root.
func SafeJoin(root, rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("%w: empty path", ErrUnsafePath)
	}
	if strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("%w: NUL byte in %q", ErrUnsafePath, rel)
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) {
		return "", fmt.Errorf("%w: absolute path %q", ErrUnsafePath, rel)
	}
	cleaned := filepath.Clean(filepath.FromSlash(rel))
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q escapes root", ErrUnsafePath, rel)
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve root %q: %w", root, err)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("resolve root %q: %w", root, err)
	}

	joined := filepath.Join(realRoot, cleaned)
	if !within(realRoot, joined) {
		return "", fmt.Errorf("%w: %q escapes root", ErrUnsafePath, rel)
	}
	if err := checkExistingPrefix(realRoot, joined); err != nil {
		return "", fmt.Errorf("%w: %q: %v", ErrUnsafePath, rel, err)
	}
	return joined, nil
}

// checkExistingPrefix walks every component of p below root and resolves the
// symlinks of those that exist, failing if any resolves outside root.
func checkExistingPrefix(root, p string) error {
	relPart, err := filepath.Rel(root, p)
	if err != nil {
		return err
	}
	if relPart == "." {
		return nil
	}
	cur := root
	for _, part := range strings.Split(relPart, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil // the rest does not exist yet; nothing more to resolve
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		target, err := filepath.EvalSymlinks(cur)
		if err != nil {
			return fmt.Errorf("symlink %s cannot be resolved", part)
		}
		if !within(root, target) {
			return fmt.Errorf("symlink %s points outside root", part)
		}
	}
	return nil
}

// within reports whether p is root or lies below it. Both must be clean.
func within(root, p string) bool {
	if p == root {
		return true
	}
	return strings.HasPrefix(p, root+string(filepath.Separator))
}
