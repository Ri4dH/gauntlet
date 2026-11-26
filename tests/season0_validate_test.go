package tests

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gauntlet/internal/gitx"
	"gauntlet/internal/season"
)

// TestSeason0Validates is the acceptance test for build step 5: the
// validator passes on seasons/season0 (every check runs in the season image
// with the exact judge commands). It takes about two minutes, so it is
// skipped with -short.
func TestSeason0Validates(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs every reference patch in judge containers")
	}
	d := docker(t)
	dir, _ := filepath.Abs(filepath.Join("..", "seasons", "season0"))
	scratch := t.TempDir()
	git, err := gitx.New(gitx.Options{ExcludesFile: filepath.Join(scratch, "excludes")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	report, err := season.Validate(ctx, dir, "season.yaml", season.ValidateOptions{
		Docker: d, Git: git, ScratchDir: scratch, Limits: testLimits, Timeout: 5 * time.Minute, Parallel: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK() {
		var b strings.Builder
		report.Write(&b)
		t.Fatalf("season0 does not validate:\n%s", b.String())
	}
	if len(report.Checks) != 33 {
		t.Errorf("expected 33 checks, got %d", len(report.Checks))
	}
}
