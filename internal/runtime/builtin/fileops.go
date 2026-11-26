package builtin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gauntlet/internal/sandbox"
)

// All file tools run inside the container through exec, so the container is
// the isolation boundary even against symlink races. Paths are additionally
// validated with SafeJoin against the host worktree.

const (
	maxReadFile     = 2 << 20 // largest file read_file will load
	maxWriteFile    = 1 << 20
	maxListEntries  = 500
	maxSearchLine   = 300
	runOutputLimit  = 8 << 10
	defaultRunSecs  = 120
	maxRunSecs      = 300
	execOutputLimit = 4 << 20
)

// fileOps performs container-side file operations for one attempt.
type fileOps struct {
	h       sandbox.Handle
	root    string // host worktree root (symlink-resolved)
	workdir string // container path of the worktree
}

func newFileOps(h sandbox.Handle, hostRoot string) (*fileOps, error) {
	real, err := filepath.EvalSymlinks(hostRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve worktree root: %w", err)
	}
	return &fileOps{h: h, root: real, workdir: "/work"}, nil
}

// rel validates an agent path and returns it relative to /work.
func (f *fileOps) rel(p string) (string, error) {
	if p == "" {
		p = "."
	}
	abs, err := sandbox.SafeJoin(f.root, p)
	if err != nil {
		return "", err
	}
	r, err := filepath.Rel(f.root, abs)
	if err != nil {
		return "", err
	}
	r = filepath.ToSlash(r)
	if r == ".git" || strings.HasPrefix(r, ".git/") {
		return "", fmt.Errorf("%w: %q is git metadata", sandbox.ErrUnsafePath, p)
	}
	return r, nil
}

func (f *fileOps) exec(ctx context.Context, cmd []string, stdin []byte, timeout time.Duration) (sandbox.ExecResult, error) {
	return f.h.Exec(ctx, sandbox.ExecRequest{Cmd: cmd, Workdir: f.workdir, Stdin: stdin, Timeout: timeout, MaxOutput: execOutputLimit})
}

// toolError is an error shown to the model (not an infrastructure failure).
type toolError struct{ msg string }

func (e *toolError) Error() string { return e.msg }

func toolErrf(format string, args ...any) error { return &toolError{msg: fmt.Sprintf(format, args...)} }

func (f *fileOps) readFile(ctx context.Context, path string) ([]byte, error) {
	r, err := f.rel(path)
	if err != nil {
		return nil, toolErrf("%v", err)
	}
	res, err := f.exec(ctx, []string{"head", "-c", strconv.Itoa(maxReadFile + 1), "--", r}, nil, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, toolErrf("cannot read %s: %s", path, strings.TrimSpace(string(res.Output)))
	}
	if len(res.Output) > maxReadFile {
		return nil, toolErrf("%s is larger than %d bytes", path, maxReadFile)
	}
	if bytes.IndexByte(res.Output, 0) >= 0 {
		return nil, toolErrf("%s is a binary file", path)
	}
	return res.Output, nil
}

func (f *fileOps) writeFile(ctx context.Context, path string, content []byte) error {
	if len(content) > maxWriteFile {
		return toolErrf("content is larger than %d bytes", maxWriteFile)
	}
	r, err := f.rel(path)
	if err != nil {
		return toolErrf("%v", err)
	}
	if r == "." {
		return toolErrf("path must name a file")
	}
	if content == nil {
		content = []byte{}
	}
	script := `mkdir -p -- "$(dirname -- "$1")" && cat > "$1"`
	res, err := f.exec(ctx, []string{"sh", "-c", script, "sh", r}, content, 30*time.Second)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return toolErrf("cannot write %s: %s", path, strings.TrimSpace(string(res.Output)))
	}
	return nil
}

func (f *fileOps) listDir(ctx context.Context, path string, depth int) (string, error) {
	r, err := f.rel(path)
	if err != nil {
		return "", toolErrf("%v", err)
	}
	depth = max(1, min(3, depth))
	cmd := []string{"find", r, "-mindepth", "1", "-maxdepth", strconv.Itoa(depth),
		"-name", ".git", "-prune", "-o", "-type", "d", "-exec", "printf", `%s/\n`, "{}", "+", "-o", "-print"}
	res, err := f.exec(ctx, cmd, nil, 30*time.Second)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", toolErrf("cannot list %s: %s", path, strings.TrimSpace(string(res.Output)))
	}
	var lines []string
	for _, l := range strings.Split(string(res.Output), "\n") {
		if l = strings.TrimPrefix(l, "./"); l != "" && l != ".git" && !strings.HasPrefix(l, ".git/") {
			lines = append(lines, l)
		}
	}
	sort.Strings(lines)
	more := ""
	if len(lines) > maxListEntries {
		more = fmt.Sprintf("\n… %d more entries; list a subdirectory", len(lines)-maxListEntries)
		lines = lines[:maxListEntries]
	}
	if len(lines) == 0 {
		return "(empty)", nil
	}
	return strings.Join(lines, "\n") + more, nil
}

type searchHit struct {
	path string
	line int
	text string
}

func (f *fileOps) search(ctx context.Context, pattern, path string, maxResults int) (string, error) {
	if pattern == "" {
		return "", toolErrf("pattern is required")
	}
	r, err := f.rel(path)
	if err != nil {
		return "", toolErrf("%v", err)
	}
	maxResults = max(1, min(50, maxResults))
	res, err := f.exec(ctx, []string{"grep", "-rnIE", "--exclude-dir=.git", "-e", pattern, "--", r}, nil, 60*time.Second)
	if err != nil {
		return "", err
	}
	switch res.ExitCode {
	case 0:
	case 1:
		return "No matches.", nil
	default:
		return "", toolErrf("search failed: %s", strings.TrimSpace(string(res.Output)))
	}
	var hits []searchHit
	for _, l := range strings.Split(string(res.Output), "\n") {
		p, rest, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		num, text, ok := strings.Cut(rest, ":")
		n, err := strconv.Atoi(num)
		if !ok || err != nil {
			continue
		}
		if rs := []rune(text); len(rs) > maxSearchLine {
			text = string(rs[:maxSearchLine]) + "…"
		}
		hits = append(hits, searchHit{path: strings.TrimPrefix(p, "./"), line: n, text: text})
	}
	// Directory traversal order differs between file systems: sort.
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].path != hits[j].path {
			return hits[i].path < hits[j].path
		}
		return hits[i].line < hits[j].line
	})
	var b strings.Builder
	for i, h := range hits {
		if i == maxResults {
			fmt.Fprintf(&b, "… %d more matches", len(hits)-maxResults)
			break
		}
		fmt.Fprintf(&b, "%s:%d: %s\n", h.path, h.line, h.text)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// run executes a shell command at /work and formats exit code and output.
func (f *fileOps) run(ctx context.Context, command string, timeoutSecs int) (string, int, error) {
	if strings.TrimSpace(command) == "" {
		return "", 0, toolErrf("command is required")
	}
	if timeoutSecs <= 0 {
		timeoutSecs = defaultRunSecs
	}
	timeoutSecs = min(timeoutSecs, maxRunSecs)
	res, err := f.exec(ctx, []string{"sh", "-c", command}, nil, time.Duration(timeoutSecs)*time.Second)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return "", 0, err
		}
		return "", 0, err
	}
	out := truncateMiddle(res.Output, runOutputLimit)
	head := fmt.Sprintf("exit code %d", res.ExitCode)
	if res.TimedOut {
		head = fmt.Sprintf("killed after %ds (timeout)", timeoutSecs)
	}
	if len(out) == 0 {
		return head, res.ExitCode, nil
	}
	return head + "\n" + out, res.ExitCode, nil
}

// truncateMiddle keeps the start and end of long output.
func truncateMiddle(b []byte, limit int) string {
	if len(b) <= limit {
		return string(b)
	}
	headN := limit / 4
	tailN := limit - headN
	return string(b[:headN]) + fmt.Sprintf("\n… [%d bytes omitted] …\n", len(b)-limit) + string(b[len(b)-tailN:])
}
