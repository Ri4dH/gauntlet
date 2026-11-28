package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Engine starts isolated containers.
type Engine interface {
	// Start creates and starts a container from spec and returns a handle.
	Start(ctx context.Context, spec Spec) (Handle, error)
}

// Handle is a running container.
type Handle interface {
	// ID returns the container ID.
	ID() string
	// Exec runs a command inside the container.
	Exec(ctx context.Context, req ExecRequest) (ExecResult, error)
	// Close stops and removes the container.
	Close(ctx context.Context) error
}

// Network modes.
const (
	// NetworkNone disables networking (builtin agents and judge containers).
	NetworkNone = "none"
	// InternalNetwork is the internal-only network shared with the meter
	// proxy and the MCP endpoint (CLI agents).
	InternalNetwork = "gauntlet-internal"
)

// Mount is a bind mount from the host.
type Mount struct {
	Source   string // host path (absolute)
	Target   string // container path (absolute)
	ReadOnly bool
}

// Limits are per-container resource limits.
type Limits struct {
	CPUs      float64
	Memory    int64 // bytes
	PidsLimit int64
}

// Spec describes a container to start.
type Spec struct {
	Image   string
	Name    string // optional container name
	Mounts  []Mount
	Network string // NetworkNone or a network name
	Env     []string
	// User is "uid:gid"; it must not be root. Empty means the host user.
	User    string
	Workdir string
	Limits  Limits
	// TmpfsSize caps the writable /tmp (for example "256m").
	TmpfsSize string
	Labels    map[string]string
}

// Validate checks a spec before anything is created.
func (s Spec) Validate() error {
	if s.Image == "" {
		return errors.New("sandbox: image is required")
	}
	if s.Network == "" {
		return errors.New("sandbox: network must be set explicitly (none or a network name)")
	}
	if s.User == "0" || strings.HasPrefix(s.User, "0:") || s.User == "root" || strings.HasPrefix(s.User, "root:") {
		return errors.New("sandbox: containers must not run as root")
	}
	for _, m := range s.Mounts {
		if !strings.HasPrefix(m.Source, "/") || !strings.HasPrefix(m.Target, "/") {
			return fmt.Errorf("sandbox: mount %s -> %s must use absolute paths", m.Source, m.Target)
		}
	}
	if s.Limits.CPUs <= 0 || s.Limits.Memory <= 0 || s.Limits.PidsLimit <= 0 {
		return errors.New("sandbox: cpus, memory and pids_limit must be set")
	}
	return nil
}

// ExecRequest is one command to run in a container.
type ExecRequest struct {
	Cmd     []string
	Workdir string
	Env     []string
	Stdin   []byte
	// Timeout kills the command after this long (0 = only ctx).
	Timeout time.Duration
	// MaxOutput caps captured combined output in bytes (0 = 1 MiB).
	MaxOutput int
	// Stdout, if set, receives stdout as it is produced (uncapped); Output
	// then holds only stderr. CLI runtimes stream their event lines here.
	Stdout io.Writer
}

// ExecResult is the outcome of a command.
type ExecResult struct {
	ExitCode  int
	Output    []byte // combined stdout and stderr, capped
	Truncated bool
	TimedOut  bool
}

// DefaultMaxOutput is used when ExecRequest.MaxOutput is 0.
const DefaultMaxOutput = 1 << 20

// cappedBuffer keeps the first max bytes written and counts the rest.
type cappedBuffer struct {
	buf       []byte
	max       int
	truncated bool
}

func newCappedBuffer(max int) *cappedBuffer {
	if max <= 0 {
		max = DefaultMaxOutput
	}
	return &cappedBuffer{max: max}
}

// Write implements io.Writer; it never fails so producers keep draining.
func (c *cappedBuffer) Write(p []byte) (int, error) {
	room := c.max - len(c.buf)
	if room > 0 {
		if len(p) <= room {
			c.buf = append(c.buf, p...)
		} else {
			c.buf = append(c.buf, p[:room]...)
			c.truncated = true
		}
	} else if len(p) > 0 {
		c.truncated = true
	}
	return len(p), nil
}

// timeoutExitCode is what `timeout -s KILL` and our local runner report.
const timeoutExitCode = 137
