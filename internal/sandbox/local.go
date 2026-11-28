package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// UnsafeLocal is a Handle that runs commands directly on the host, with the
// container path /work mapped to Root. It provides NO isolation and exists
// only so runtime tests can run without Docker. Never use it for real agents.
type UnsafeLocal struct {
	Root string
}

// NewUnsafeLocal returns a host-local handle rooted at root.
func NewUnsafeLocal(root string) *UnsafeLocal { return &UnsafeLocal{Root: root} }

// ID implements Handle.
func (l *UnsafeLocal) ID() string { return "local:" + l.Root }

// Close implements Handle.
func (l *UnsafeLocal) Close(context.Context) error { return nil }

// Exec implements Handle. Workdir "/work" (or a path below it) maps to Root.
func (l *UnsafeLocal) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	if len(req.Cmd) == 0 {
		return ExecResult{}, errors.New("sandbox: empty command")
	}
	dir := l.Root
	if wd := req.Workdir; wd != "" && wd != "/work" {
		rel, ok := strings.CutPrefix(wd, "/work/")
		if !ok {
			return ExecResult{}, fmt.Errorf("sandbox: local workdir %q is outside /work", wd)
		}
		dir = filepath.Join(l.Root, rel)
	}
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, req.Cmd[0], req.Cmd[1:]...)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + l.Root, "LC_ALL=C"}, req.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	if req.Stdin != nil {
		cmd.Stdin = bytes.NewReader(req.Stdin)
	}
	out := newCappedBuffer(req.MaxOutput)
	cmd.Stdout, cmd.Stderr = out, out
	if req.Stdout != nil {
		cmd.Stdout = req.Stdout
	}
	err := cmd.Run()
	res := ExecResult{Output: out.buf, Truncated: out.truncated}
	if req.Timeout > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		res.ExitCode, res.TimedOut = timeoutExitCode, true
		return res, nil
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return ExecResult{}, fmt.Errorf("local exec: %w", err)
	}
	return res, nil
}
