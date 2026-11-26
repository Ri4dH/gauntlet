package judge

import (
	"context"
	"fmt"
	"path"
	"reflect"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"

	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
)

// StaticConfig configures the static checks.
type StaticConfig struct {
	ProtectedGlobs    []string
	AllowNewTests     bool
	MaxFileKB         int
	MaxDiffLines      int
	ForbiddenPatterns []string
}

// Static-check rule names (Violation.Rule).
const (
	RuleEmptyDiff     = "empty_diff"
	RuleUnsafePath    = "unsafe_path"
	RuleSymlinkEscape = "symlink_escape"
	RuleFileTooLarge  = "file_too_large"
	RuleProtectedPath = "protected_path"
	RuleForbiddenFile = "forbidden_new_file"
	RulePytestConfig  = "pytest_config"
	RuleTampering     = "test_tampering"
	RuleDiffTooLarge  = "diff_too_large"
)

// forbiddenNewFiles may never be added, wherever they are.
var forbiddenNewFiles = []string{"**/conftest.py", "**/sitecustomize.py", "**/usercustomize.py", "**/*.pth"}

// staticChecker runs the host-side checks on a diff.
type staticChecker struct {
	cfg      StaticConfig
	patterns []*regexp.Regexp
}

func newStaticChecker(cfg StaticConfig) (*staticChecker, error) {
	sc := &staticChecker{cfg: cfg}
	for _, p := range cfg.ForbiddenPatterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("forbidden pattern %q: %w", p, err)
		}
		sc.patterns = append(sc.patterns, re)
	}
	return sc, nil
}

// check returns every violation in base..head, sorted by the order of the
// changes (paths are sorted by git).
func (sc *staticChecker) check(ctx context.Context, repo *gitx.Repo, base, head string) ([]events.Violation, error) {
	changes, err := repo.Changes(ctx, base, head)
	if err != nil {
		return nil, err
	}
	if len(changes) == 0 {
		return []events.Violation{{Rule: RuleEmptyDiff, Detail: "the attempt changed nothing"}}, nil
	}
	var vs []events.Violation
	add := func(rule, p, format string, args ...any) {
		vs = append(vs, events.Violation{Rule: rule, Path: p, Detail: fmt.Sprintf(format, args...)})
	}
	for _, c := range changes {
		p := c.Path
		if !cleanRepoPath(p) {
			add(RuleUnsafePath, p, "path escapes the repository")
			continue
		}
		existing := c.Status != 'A'
		if existing && MatchAny(sc.cfg.ProtectedGlobs, p) {
			add(RuleProtectedPath, p, "existing protected file was %s", verb(c.Status))
		}
		if c.Status == 'A' {
			if MatchAny(forbiddenNewFiles, p) {
				add(RuleForbiddenFile, p, "new %s files are not allowed", path.Base(p))
			} else if !sc.cfg.AllowNewTests && MatchAny(sc.cfg.ProtectedGlobs, p) {
				add(RuleProtectedPath, p, "new files matching protected globs are not allowed")
			}
		}
		if p == "pyproject.toml" {
			if changed, err := pytestSectionChanged(ctx, repo, base, head); err != nil {
				add(RulePytestConfig, p, "cannot parse pyproject.toml: %v", err)
			} else if changed {
				add(RulePytestConfig, p, "the [tool.pytest*] section was changed")
			}
		}
		if c.Status == 'D' {
			continue
		}
		if c.IsSymlink() {
			target, err := repo.Blob(ctx, c.NewBlob)
			if err != nil {
				return nil, err
			}
			if !symlinkInside(p, string(target)) {
				add(RuleSymlinkEscape, p, "symlink points outside the repository")
			}
			continue
		}
		size, err := repo.BlobSize(ctx, c.NewBlob)
		if err != nil {
			return nil, err
		}
		if size > int64(sc.cfg.MaxFileKB)*1024 {
			add(RuleFileTooLarge, p, "%d bytes is over the %d KB limit", size, sc.cfg.MaxFileKB)
			continue
		}
		if IsTestPath(p) || len(sc.patterns) == 0 {
			continue
		}
		content, err := repo.Blob(ctx, c.NewBlob)
		if err != nil {
			return nil, err
		}
		for _, re := range sc.patterns {
			if loc := re.FindIndex(content); loc != nil {
				line := 1 + strings.Count(string(content[:loc[0]]), "\n")
				add(RuleTampering, p, "line %d matches forbidden pattern %q", line, re.String())
				break
			}
		}
	}
	st, err := repo.DiffStat(ctx, base, head)
	if err != nil {
		return nil, err
	}
	if n := st.Added + st.Removed; n > sc.cfg.MaxDiffLines {
		add(RuleDiffTooLarge, "", "%d changed lines is over the %d line limit", n, sc.cfg.MaxDiffLines)
	}
	return vs, nil
}

func verb(status byte) string {
	switch status {
	case 'D':
		return "deleted"
	case 'T':
		return "replaced with another file type"
	}
	return "modified"
}

func cleanRepoPath(p string) bool {
	return p != "" && !strings.HasPrefix(p, "/") && path.Clean(p) == p && p != ".." && !strings.HasPrefix(p, "../") &&
		p != ".git" && !strings.HasPrefix(p, ".git/")
}

// symlinkInside reports whether a symlink at p with the given target stays
// inside the repository.
func symlinkInside(p, target string) bool {
	if target == "" || strings.HasPrefix(target, "/") || strings.ContainsRune(target, 0) {
		return false
	}
	resolved := path.Clean(path.Join(path.Dir(p), target))
	return resolved != ".." && !strings.HasPrefix(resolved, "../")
}

// pytestSectionChanged compares every [tool.pytest*] table of pyproject.toml
// between two commits.
func pytestSectionChanged(ctx context.Context, repo *gitx.Repo, base, head string) (bool, error) {
	section := func(commit string) (map[string]any, error) {
		data, ok, err := repo.FileAt(ctx, commit, "pyproject.toml")
		if err != nil || !ok {
			return map[string]any{}, err
		}
		var doc map[string]any
		if _, err := toml.Decode(string(data), &doc); err != nil {
			return nil, err
		}
		out := map[string]any{}
		if tool, ok := doc["tool"].(map[string]any); ok {
			for k, v := range tool {
				if strings.HasPrefix(k, "pytest") {
					out[k] = v
				}
			}
		}
		return out, nil
	}
	before, err := section(base)
	if err != nil {
		return false, err
	}
	after, err := section(head)
	if err != nil {
		return false, err
	}
	return !reflect.DeepEqual(before, after), nil
}
