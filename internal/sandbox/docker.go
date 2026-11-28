package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

// Docker is the Engine backed by the Docker Engine API.
type Docker struct {
	cli *client.Client
}

// NewDocker connects to Docker. It honours DOCKER_HOST; otherwise it tries
// the standard socket and then Docker Desktop's per-user socket.
func NewDocker(ctx context.Context) (*Docker, error) {
	var hosts []string
	if h := os.Getenv("DOCKER_HOST"); h != "" {
		hosts = []string{h}
	} else {
		hosts = []string{"unix:///var/run/docker.sock"}
		if home, err := os.UserHomeDir(); err == nil {
			hosts = append(hosts, "unix://"+filepath.Join(home, ".docker", "run", "docker.sock"))
		}
	}
	var lastErr error
	for _, h := range hosts {
		cli, err := client.New(client.WithHost(h), client.WithAPIVersionNegotiation())
		if err != nil {
			lastErr = err
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err = cli.Ping(pctx, client.PingOptions{NegotiateAPIVersion: true})
		cancel()
		if err == nil {
			return &Docker{cli: cli}, nil
		}
		cli.Close()
		lastErr = err
	}
	return nil, fmt.Errorf("connect to docker: %w", lastErr)
}

// Client exposes the underlying API client (for image builds and networks).
func (d *Docker) Client() *client.Client { return d.cli }

// Close releases the API client.
func (d *Docker) Close() error { return d.cli.Close() }

// HostUser returns "uid:gid" of the current process, used so files written
// in bind mounts belong to the host user.
func HostUser() string { return fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()) }

// Start implements Engine. Containers run as a non-root user with every
// capability dropped, no-new-privileges, a read-only root filesystem and a
// tmpfs /tmp; the only other writable paths are the bind mounts.
func (d *Docker) Start(ctx context.Context, s Spec) (Handle, error) {
	if s.User == "" {
		s.User = HostUser()
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	tmpfs := "rw,nosuid,nodev,mode=1777,size=256m"
	if s.TmpfsSize != "" {
		tmpfs = "rw,nosuid,nodev,mode=1777,size=" + s.TmpfsSize
	}
	pids := s.Limits.PidsLimit
	init := true
	hc := &container.HostConfig{
		NetworkMode:    container.NetworkMode(s.Network),
		CapDrop:        []string{"ALL"},
		SecurityOpt:    []string{"no-new-privileges"},
		ReadonlyRootfs: true,
		Tmpfs:          map[string]string{"/tmp": tmpfs},
		Init:           &init,
		Resources: container.Resources{
			NanoCPUs:  int64(s.Limits.CPUs * 1e9),
			Memory:    s.Limits.Memory,
			PidsLimit: &pids,
		},
	}
	for _, m := range s.Mounts {
		hc.Mounts = append(hc.Mounts, mount.Mount{Type: mount.TypeBind, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	env := append([]string{"HOME=/tmp"}, s.Env...)
	cfg := &container.Config{
		Image:      s.Image,
		Cmd:        []string{"sleep", "infinity"},
		User:       s.User,
		WorkingDir: s.Workdir,
		Env:        env,
		Labels:     map[string]string{"gauntlet": "1"},
	}
	for k, v := range s.Labels {
		cfg.Labels[k] = v
	}
	created, err := d.cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: cfg, HostConfig: hc, Name: s.Name})
	if err != nil {
		return nil, fmt.Errorf("create container: %w", err)
	}
	h := &dockerHandle{cli: d.cli, id: created.ID}
	if _, err := d.cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		h.Close(context.WithoutCancel(ctx)) //nolint:errcheck // best effort cleanup
		return nil, fmt.Errorf("start container: %w", err)
	}
	return h, nil
}

type dockerHandle struct {
	cli    *client.Client
	id     string
	closed sync.Once
}

func (h *dockerHandle) ID() string { return h.id }

// Exec implements Handle. A timeout wraps the command in `timeout -s KILL`,
// so the image must provide coreutils or busybox timeout.
func (h *dockerHandle) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	if len(req.Cmd) == 0 {
		return ExecResult{}, errors.New("sandbox: empty command")
	}
	cmd := req.Cmd
	if req.Timeout > 0 {
		secs := int(req.Timeout.Seconds())
		if secs < 1 {
			secs = 1
		}
		cmd = append([]string{"timeout", "-s", "KILL", strconv.Itoa(secs)}, cmd...)
	}
	created, err := h.cli.ExecCreate(ctx, h.id, client.ExecCreateOptions{
		AttachStdin: req.Stdin != nil, AttachStdout: true, AttachStderr: true,
		Env: req.Env, WorkingDir: req.Workdir, Cmd: cmd,
	})
	if err != nil {
		return ExecResult{}, fmt.Errorf("exec create: %w", err)
	}
	att, err := h.cli.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return ExecResult{}, fmt.Errorf("exec attach: %w", err)
	}
	defer att.Close()

	if req.Stdin != nil {
		go func() {
			att.Conn.Write(req.Stdin) //nolint:errcheck // the process may exit early
			att.CloseWrite()          //nolint:errcheck
		}()
	}
	out := newCappedBuffer(req.MaxOutput)
	done := make(chan error, 1)
	go func() {
		var stdout io.Writer = out
		if req.Stdout != nil {
			stdout = req.Stdout
		}
		_, err := stdcopy.StdCopy(stdout, out, att.Reader)
		done <- err
	}()
	// The Go-side deadline is a backstop slightly after the in-container kill.
	var backstop <-chan time.Time
	if req.Timeout > 0 {
		t := time.NewTimer(req.Timeout + 5*time.Second)
		defer t.Stop()
		backstop = t.C
	}
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, io.EOF) {
			return ExecResult{}, fmt.Errorf("exec output: %w", err)
		}
	case <-backstop:
		return ExecResult{ExitCode: timeoutExitCode, Output: out.buf, Truncated: out.truncated, TimedOut: true}, nil
	case <-ctx.Done():
		return ExecResult{}, ctx.Err()
	}
	insp, err := h.cli.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
	if err != nil {
		return ExecResult{}, fmt.Errorf("exec inspect: %w", err)
	}
	res := ExecResult{ExitCode: insp.ExitCode, Output: out.buf, Truncated: out.truncated}
	res.TimedOut = req.Timeout > 0 && insp.ExitCode == timeoutExitCode
	return res, nil
}

// Close implements Handle.
func (h *dockerHandle) Close(ctx context.Context) error {
	var err error
	h.closed.Do(func() {
		_, err = h.cli.ContainerRemove(ctx, h.id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	})
	if err != nil {
		return fmt.Errorf("remove container %s: %w", h.id, err)
	}
	return nil
}
