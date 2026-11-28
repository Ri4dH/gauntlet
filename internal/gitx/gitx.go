// Package gitx wraps the git CLI. Agent worktrees contain files the agent
// controls, so every command here is hardened: the git directory is always
// passed explicitly (a planted .git file is never trusted), hooks and
// fsmonitor are disabled, the user's global and system config are ignored,
// and commit identity and dates are fixed so commit hashes are deterministic.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// DefaultExcludes are untracked paths never committed from a worktree
// (tool caches that tests create).
var DefaultExcludes = []string{"__pycache__/", "*.pyc", ".pytest_cache/", ".mypy_cache/", ".ruff_cache/", "node_modules/", ".coverage"}

// Options configures a Git.
type Options struct {
	// Bin is the git binary (default "git").
	Bin string
	// Date is the fixed author and committer date (default 2000-01-01).
	Date string
	// Name and Email are the fixed commit identity.
	Name, Email string
	// Excludes are extra untracked patterns to ignore (DefaultExcludes if nil).
	Excludes []string
	// ExcludesFile is where the exclude list is written; it must be outside
	// any agent-writable path. Defaults to a file in os.TempDir.
	ExcludesFile string
}

// Git runs hardened git commands.
type Git struct {
	bin      string
	env      []string
	excludes string
}

// New returns a Git and writes its excludes file.
func New(o Options) (*Git, error) {
	if o.Bin == "" {
		o.Bin = "git"
	}
	if o.Date == "" {
		o.Date = "2000-01-01T00:00:00Z"
	}
	if o.Name == "" {
		o.Name = "Gauntlet"
	}
	if o.Email == "" {
		o.Email = "gauntlet@localhost"
	}
	if o.Excludes == nil {
		o.Excludes = DefaultExcludes
	}
	if o.ExcludesFile == "" {
		f, err := os.CreateTemp("", "gauntlet-excludes-*")
		if err != nil {
			return nil, fmt.Errorf("create git excludes file: %w", err)
		}
		f.Close()
		o.ExcludesFile = f.Name()
	}
	if err := os.WriteFile(o.ExcludesFile, []byte(strings.Join(o.Excludes, "\n")+"\n"), 0o644); err != nil {
		return nil, fmt.Errorf("write git excludes file: %w", err)
	}
	env := []string{
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=" + o.Name, "GIT_AUTHOR_EMAIL=" + o.Email, "GIT_AUTHOR_DATE=" + o.Date,
		"GIT_COMMITTER_NAME=" + o.Name, "GIT_COMMITTER_EMAIL=" + o.Email, "GIT_COMMITTER_DATE=" + o.Date,
		"LC_ALL=C", "HOME=" + os.TempDir(),
	}
	if p := os.Getenv("PATH"); p != "" {
		env = append(env, "PATH="+p)
	}
	return &Git{bin: o.Bin, env: env, excludes: o.ExcludesFile}, nil
}

// hardening flags placed before every subcommand.
func (g *Git) baseArgs() []string {
	return []string{
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "commit.gpgsign=false",
		"-c", "core.excludesFile=" + g.excludes, "-c", "core.autocrlf=false", "-c", "core.symlinks=true",
		"-c", "protocol.file.allow=always", "-c", "diff.renames=false", "-c", "init.defaultBranch=main",
		"-c", "gc.auto=0", "-c", "maintenance.auto=false",
	}
}

// Error is a failed git command.
type Error struct {
	Args   []string
	Code   int
	Stderr string
}

func (e *Error) Error() string {
	return fmt.Sprintf("git %s: exit %d: %s", strings.Join(e.Args, " "), e.Code, strings.TrimSpace(e.Stderr))
}

// run executes git in dir with the hardened environment.
func (g *Git) run(ctx context.Context, dir string, stdin []byte, args ...string) (string, error) {
	return g.runEnv(ctx, dir, stdin, nil, args...)
}

// runEnv is run with extra environment variables.
func (g *Git) runEnv(ctx context.Context, dir string, stdin []byte, extraEnv []string, args ...string) (string, error) {
	full := append(g.baseArgs(), args...)
	cmd := exec.CommandContext(ctx, g.bin, full...)
	cmd.Dir = dir
	cmd.Env = append(append([]string(nil), g.env...), extraEnv...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return out.String(), &Error{Args: args, Code: ee.ExitCode(), Stderr: errb.String()}
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out.String(), nil
}

// Repo is a repository whose git directory Gauntlet owns.
type Repo struct {
	g      *Git
	Dir    string // working tree
	GitDir string // <Dir>/.git
}

// Open returns a Repo for an existing repository at dir.
func (g *Git) Open(dir string) (*Repo, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	gd := filepath.Join(abs, ".git")
	if info, err := os.Stat(gd); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%s is not a git repository with a .git directory", dir)
	}
	return &Repo{g: g, Dir: abs, GitDir: gd}, nil
}

// Git runs a git command against the repository's own git directory.
func (r *Repo) Git(ctx context.Context, args ...string) (string, error) {
	return r.g.run(ctx, r.Dir, nil, append([]string{"--git-dir=" + r.GitDir, "--work-tree=" + r.Dir}, args...)...)
}

// InitFromDir creates a new repository at dst holding a copy of src (which
// must not be inside dst), commits it as the base commit on branch main and
// returns the commit hash.
func (g *Git) InitFromDir(ctx context.Context, src, dst, message string) (*Repo, string, error) {
	if err := copyTree(src, dst); err != nil {
		return nil, "", fmt.Errorf("copy %s: %w", src, err)
	}
	if _, err := g.run(ctx, dst, nil, "init", "-q", "-b", "main"); err != nil {
		return nil, "", err
	}
	r, err := g.Open(dst)
	if err != nil {
		return nil, "", err
	}
	if _, err := r.Git(ctx, "add", "-A"); err != nil {
		return nil, "", err
	}
	if _, err := r.Git(ctx, "commit", "-q", "--allow-empty", "-m", message); err != nil {
		return nil, "", err
	}
	head, err := r.RevParse(ctx, "HEAD")
	return r, head, err
}

// RevParse resolves a revision to a full commit hash.
func (r *Repo) RevParse(ctx context.Context, rev string) (string, error) {
	if strings.HasPrefix(rev, "-") {
		return "", fmt.Errorf("invalid revision %q", rev)
	}
	out, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", rev, err)
	}
	return strings.TrimSpace(out), nil
}

// Diff returns the unified diff between two commits.
func (r *Repo) Diff(ctx context.Context, base, head string) (string, error) {
	return r.Git(ctx, "diff", "--no-color", "--no-ext-diff", "--binary", base, head, "--")
}

// DiffStat summarizes the changes between two commits.
type DiffStat struct {
	Files   []string
	Added   int
	Removed int
}

// DiffStat returns changed files and line counts between two commits.
func (r *Repo) DiffStat(ctx context.Context, base, head string) (DiffStat, error) {
	out, err := r.Git(ctx, "diff", "--numstat", "--no-color", "--no-ext-diff", "-z", base, head, "--")
	if err != nil {
		return DiffStat{}, err
	}
	return parseNumstatZ(out), nil
}

// parseNumstatZ parses `git diff --numstat -z` (renames are disabled).
func parseNumstatZ(out string) DiffStat {
	var st DiffStat
	for _, rec := range strings.Split(out, "\x00") {
		parts := strings.SplitN(rec, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		var a, d int
		fmt.Sscanf(parts[0], "%d", &a) // "-" for binary files leaves 0
		fmt.Sscanf(parts[1], "%d", &d)
		st.Added += a
		st.Removed += d
		st.Files = append(st.Files, parts[2])
	}
	return st
}
