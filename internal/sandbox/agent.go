package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
)

// gitPlaceholder is mounted read-only over /work/.git in agent containers.
// The real .git file points at a host path; hiding it keeps host paths out of
// the container and stops the agent from redirecting git on the host.
const gitPlaceholder = "gitdir: /nonexistent\n"

// WriteGitPlaceholder writes the placeholder file into dir (which must not
// be agent-writable) and returns its path.
func WriteGitPlaceholder(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "gitfile-placeholder")
	if err := os.WriteFile(p, []byte(gitPlaceholder), 0o444); err != nil && !os.IsPermission(err) {
		return "", fmt.Errorf("write git placeholder: %w", err)
	}
	return p, nil
}

// AgentSpec returns the container spec for an attempt: the worktree mounted
// read-write at /work, the git placeholder over /work/.git, and the given
// network (NetworkNone for builtin runtimes, InternalNetwork for CLI ones).
// Hidden tests, reference patches and judge config are never mounted.
func AgentSpec(image, worktree, placeholder string, limits Limits, network string, labels map[string]string) Spec {
	return Spec{
		Image: image,
		Mounts: []Mount{
			{Source: worktree, Target: "/work"},
			{Source: placeholder, Target: "/work/.git", ReadOnly: true},
		},
		Network: network,
		Workdir: "/work",
		Env:     []string{"PYTHONDONTWRITEBYTECODE=1", "PYTHONPYCACHEPREFIX=/tmp/pycache"},
		Limits:  limits,
		Labels:  labels,
	}
}
