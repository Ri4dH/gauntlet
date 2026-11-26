package tests

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gauntlet/internal/sandbox"
)

func execOK(t *testing.T, h sandbox.Handle, cmd string) sandbox.ExecResult {
	t.Helper()
	res, err := h.Exec(context.Background(), sandbox.ExecRequest{Cmd: []string{"sh", "-c", cmd}, Workdir: "/work", Timeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("exec %q: %v", cmd, err)
	}
	return res
}

func TestAgentContainerIsolation(t *testing.T) {
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, ".git"), []byte("gitdir: /host/secret/path\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := startAgent(t, work)

	checks := []struct {
		name, cmd string
		wantExit  int
		wantOut   string
	}{
		{"non-root", "test \"$(id -u)\" != 0", 0, ""},
		{"work is writable", "echo hi > /work/new.txt && cat /work/new.txt", 0, "hi"},
		{"tmp is writable", "echo hi > /tmp/x && cat /tmp/x", 0, "hi"},
		{"root fs is read-only", "touch /etc/gauntlet 2>&1", 1, "Read-only"},
		{"no network", "python -c \"import socket; socket.create_connection(('1.1.1.1', 53), 2)\" 2>&1", 1, "Network is unreachable"},
		{"git metadata hidden", "cat /work/.git", 0, "/nonexistent"},
		{"git placeholder read-only", "echo x > /work/.git 2>&1", 1, "Read-only"},
		{"no capabilities", "grep CapEff /proc/self/status", 0, "0000000000000000"},
	}
	for _, c := range checks {
		res := execOK(t, h, c.cmd)
		if (c.wantExit == 0) != (res.ExitCode == 0) || !strings.Contains(string(res.Output), c.wantOut) {
			t.Errorf("%s: exit %d output %q", c.name, res.ExitCode, res.Output)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(work, ".git")); !strings.Contains(string(data), "/host/secret/path") {
		t.Error("the host-side .git file was modified")
	}
	if data, _ := os.ReadFile(filepath.Join(work, "new.txt")); string(data) != "hi\n" {
		t.Errorf("write through bind mount not visible on host: %q", data)
	}
}

func TestExecTimeoutStdinAndOutputCap(t *testing.T) {
	h := startAgent(t, t.TempDir())
	ctx := context.Background()

	start := time.Now()
	res, err := h.Exec(ctx, sandbox.ExecRequest{Cmd: []string{"sleep", "30"}, Timeout: 2 * time.Second})
	if err != nil || !res.TimedOut || time.Since(start) > 15*time.Second {
		t.Fatalf("timeout: %+v %v after %s", res, err, time.Since(start))
	}
	res, err = h.Exec(ctx, sandbox.ExecRequest{Cmd: []string{"cat"}, Stdin: []byte("from stdin")})
	if err != nil || string(res.Output) != "from stdin" {
		t.Fatalf("stdin: %+v %v", res, err)
	}
	res, err = h.Exec(ctx, sandbox.ExecRequest{Cmd: []string{"sh", "-c", "head -c 100000 /dev/zero | tr '\\0' x; echo err >&2"}, MaxOutput: 1000})
	if err != nil || len(res.Output) != 1000 || !res.Truncated {
		t.Fatalf("cap: len=%d truncated=%v err=%v", len(res.Output), res.Truncated, err)
	}
	res, _ = h.Exec(ctx, sandbox.ExecRequest{Cmd: []string{"sh", "-c", "exit 3"}})
	if res.ExitCode != 3 {
		t.Fatalf("exit code = %d", res.ExitCode)
	}
}

func TestSpecValidationRejectsRoot(t *testing.T) {
	d := docker(t)
	_, err := d.Start(context.Background(), sandbox.Spec{Image: "x", Network: sandbox.NetworkNone, User: "0:0", Limits: testLimits})
	if err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("root container allowed: %v", err)
	}
}
