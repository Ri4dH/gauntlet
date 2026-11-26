// Package tests holds integration and end-to-end tests that need the real
// pieces: Docker, git and SQLite. Docker tests are skipped when no daemon is
// reachable, unless GAUNTLET_REQUIRE_DOCKER=1 (as in CI).
package tests

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gauntlet/internal/sandbox"
)

var (
	dockerOnce sync.Once
	dockerEng  *sandbox.Docker
	dockerErr  error
	imageOnce  sync.Once
	imageTag   string
	imageErr   error
)

// docker returns a shared Docker engine or skips the test.
func docker(t *testing.T) *sandbox.Docker {
	t.Helper()
	dockerOnce.Do(func() {
		dockerEng, dockerErr = sandbox.NewDocker(context.Background())
	})
	if dockerErr != nil {
		if os.Getenv("GAUNTLET_REQUIRE_DOCKER") == "1" {
			t.Fatalf("docker required: %v", dockerErr)
		}
		t.Skipf("docker not available: %v", dockerErr)
	}
	return dockerEng
}

// toyImage builds (once) the toy test image and returns its tag.
func toyImage(t *testing.T) string {
	t.Helper()
	d := docker(t)
	imageOnce.Do(func() {
		dir := filepath.Join("testdata", "toy", "image")
		hash, err := sandbox.ContextHash(dir)
		if err != nil {
			imageErr = err
			return
		}
		imageTag = "gauntlet-test/toy:" + hash
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		imageErr = d.BuildImage(ctx, dir, "Dockerfile", imageTag, nil)
	})
	if imageErr != nil {
		t.Fatalf("build toy image: %v", imageErr)
	}
	return imageTag
}

// testLimits are small limits for test containers.
var testLimits = sandbox.Limits{CPUs: 1, Memory: 512 << 20, PidsLimit: 128}

// startAgent starts an agent container on worktree and registers cleanup.
func startAgent(t *testing.T, worktree string) sandbox.Handle {
	t.Helper()
	d := docker(t)
	img := toyImage(t)
	ph, err := sandbox.WriteGitPlaceholder(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	h, err := d.Start(ctx, sandbox.AgentSpec(img, worktree, ph, testLimits, sandbox.NetworkNone, map[string]string{"gauntlet.test": t.Name()}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close(context.Background()) })
	return h
}
