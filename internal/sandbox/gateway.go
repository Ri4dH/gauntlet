package sandbox

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// CLI-runtime containers join InternalNetwork, a Docker network with
// Internal: true: no route to the internet or the host. Its only other
// member is the gateway, a small relay container that is also on the
// default bridge and forwards fixed ports to the meter proxy and the MCP
// endpoint, which the orchestrator serves on the host.

// EnsureInternalNetwork creates InternalNetwork if it does not exist, and
// checks that an existing one is internal.
func (d *Docker) EnsureInternalNetwork(ctx context.Context) error {
	res, err := d.cli.NetworkInspect(ctx, InternalNetwork, client.NetworkInspectOptions{})
	if err == nil {
		if !res.Network.Internal {
			return fmt.Errorf("network %s exists but is not internal; remove it so Gauntlet can recreate it", InternalNetwork)
		}
		return nil
	}
	if !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("inspect network %s: %w", InternalNetwork, err)
	}
	_, err = d.cli.NetworkCreate(ctx, InternalNetwork, client.NetworkCreateOptions{Driver: "bridge", Internal: true,
		Labels: map[string]string{"gauntlet": "1"}})
	if err != nil && !cerrdefs.IsConflict(err) {
		return fmt.Errorf("create network %s: %w", InternalNetwork, err)
	}
	return nil
}

// HostAddr returns the address the orchestrator listens on for the gateway,
// and the host name the gateway dials. Docker Desktop forwards
// host.docker.internal to the host's loopback; on Linux the gateway reaches
// the host through the default bridge's gateway address.
func (d *Docker) HostAddr(ctx context.Context) (listen, target string, err error) {
	info, err := d.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return "", "", fmt.Errorf("docker info: %w", err)
	}
	if strings.Contains(info.Info.OperatingSystem, "Docker Desktop") {
		return "127.0.0.1", "host.docker.internal", nil
	}
	res, err := d.cli.NetworkInspect(ctx, "bridge", client.NetworkInspectOptions{})
	if err != nil {
		return "", "", fmt.Errorf("inspect the bridge network: %w", err)
	}
	for _, c := range res.Network.IPAM.Config {
		if c.Gateway.Is4() {
			return c.Gateway.String(), "host.docker.internal", nil
		}
	}
	return "", "", fmt.Errorf("the bridge network has no IPv4 gateway")
}

// PullImage pulls an image unless it is present.
func (d *Docker) PullImage(ctx context.Context, ref string) error {
	if ok, err := d.ImageExists(ctx, ref); err != nil || ok {
		return err
	}
	resp, err := d.cli.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	if err := resp.Wait(ctx); err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	return nil
}

// relayScript forwards each "listen:host:port" argument with asyncio.
const relayScript = `import asyncio, sys
async def pipe(r, w):
    try:
        while True:
            d = await r.read(65536)
            if not d:
                break
            w.write(d)
            await w.drain()
    except Exception:
        pass
    finally:
        w.close()
def handler(host, port):
    async def h(r, w):
        try:
            ur, uw = await asyncio.open_connection(host, port)
        except Exception:
            w.close()
            return
        await asyncio.gather(pipe(r, uw), pipe(ur, w))
    return h
async def main():
    servers = []
    for spec in sys.argv[1:]:
        lp, host, port = spec.split(":")
        servers.append(await asyncio.start_server(handler(host, int(port)), "0.0.0.0", int(lp)))
    await asyncio.gather(*(s.serve_forever() for s in servers))
asyncio.run(main())
`

// GatewayImage runs the relay.
const GatewayImage = "python:3.12-alpine"

var aliasRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Route forwards a gateway port to the host.
type Route struct {
	Port       int // gateway port, as seen from the internal network
	HostTarget string
	HostPort   int
}

// StartGateway starts the relay: on the default bridge (to reach the host)
// and on InternalNetwork under alias. It runs hardened like every other
// container (non-root, no capabilities, read-only root).
func (d *Docker) StartGateway(ctx context.Context, alias string, routes []Route, limits Limits) (Handle, error) {
	if !aliasRe.MatchString(alias) {
		return nil, fmt.Errorf("invalid gateway alias %q", alias)
	}
	if err := d.PullImage(ctx, GatewayImage); err != nil {
		return nil, err
	}
	cmd := []string{"python3", "-c", relayScript}
	for _, r := range routes {
		cmd = append(cmd, fmt.Sprintf("%d:%s:%d", r.Port, r.HostTarget, r.HostPort))
	}
	pids := limits.PidsLimit
	init := true
	hc := &container.HostConfig{
		NetworkMode:    "bridge",
		ExtraHosts:     []string{"host.docker.internal:host-gateway"},
		CapDrop:        []string{"ALL"},
		SecurityOpt:    []string{"no-new-privileges"},
		ReadonlyRootfs: true,
		Init:           &init,
		Resources:      container.Resources{NanoCPUs: int64(limits.CPUs * 1e9), Memory: limits.Memory, PidsLimit: &pids},
	}
	cfg := &container.Config{Image: GatewayImage, Cmd: cmd, User: HostUser(), Env: []string{"PYTHONDONTWRITEBYTECODE=1"},
		Labels: map[string]string{"gauntlet": "1", "gauntlet.role": "gateway"}}
	created, err := d.cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: cfg, HostConfig: hc, Name: "gauntlet-" + alias})
	if err != nil {
		return nil, fmt.Errorf("create gateway: %w", err)
	}
	h := &dockerHandle{cli: d.cli, id: created.ID}
	if _, err := d.cli.NetworkConnect(ctx, InternalNetwork, client.NetworkConnectOptions{Container: created.ID,
		EndpointConfig: &network.EndpointSettings{Aliases: []string{alias}}}); err != nil {
		h.Close(context.WithoutCancel(ctx)) //nolint:errcheck // best effort cleanup
		return nil, fmt.Errorf("connect gateway to %s: %w", InternalNetwork, err)
	}
	if _, err := d.cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		h.Close(context.WithoutCancel(ctx)) //nolint:errcheck // best effort cleanup
		return nil, fmt.Errorf("start gateway: %w", err)
	}
	if err := waitListening(ctx, h, routes); err != nil {
		h.Close(context.WithoutCancel(ctx)) //nolint:errcheck // best effort cleanup
		return nil, err
	}
	return h, nil
}

// waitListening returns once every relay port accepts connections.
func waitListening(ctx context.Context, h Handle, routes []Route) error {
	probe := "import socket, sys\nfor p in sys.argv[1:]:\n    socket.create_connection(('127.0.0.1', int(p)), 1).close()\n"
	cmd := []string{"python3", "-c", probe}
	for _, r := range routes {
		cmd = append(cmd, strconv.Itoa(r.Port))
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		res, err := h.Exec(ctx, ExecRequest{Cmd: cmd, Timeout: 5 * time.Second})
		if err == nil && res.ExitCode == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the gateway did not start listening: %v %s", err, strings.TrimSpace(string(res.Output)))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
