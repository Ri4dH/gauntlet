package season

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
	"gauntlet/internal/judge"
	"gauntlet/internal/sandbox"
	"gauntlet/internal/work"
)

// ValidateOptions configures Validate.
type ValidateOptions struct {
	Docker     *sandbox.Docker
	Git        *gitx.Git
	ScratchDir string
	Limits     sandbox.Limits
	Timeout    time.Duration
	// Parallel is how many judge containers may run at once (default 1).
	Parallel int
	// Log receives progress lines (may be nil).
	Log io.Writer
}

// Check is one validator check with its problems.
type Check struct {
	Name     string
	Problems []string
}

// OK reports whether the check passed.
func (c Check) OK() bool { return len(c.Problems) == 0 }

// Report is the validator result.
type Report struct {
	Season string
	Checks []Check
}

// OK reports whether every check passed.
func (r Report) OK() bool {
	for _, c := range r.Checks {
		if !c.OK() {
			return false
		}
	}
	return len(r.Checks) > 0
}

// Write prints the report.
func (r Report) Write(w io.Writer) {
	failed := 0
	for _, c := range r.Checks {
		status := "PASS"
		if !c.OK() {
			status = "FAIL"
			failed++
		}
		fmt.Fprintf(w, "[%s] %s\n", status, c.Name)
		for _, p := range c.Problems {
			fmt.Fprintf(w, "       - %s\n", p)
		}
	}
	if failed == 0 {
		fmt.Fprintf(w, "\n%s: all %d checks passed\n", r.Season, len(r.Checks))
	} else {
		fmt.Fprintf(w, "\n%s: %d of %d checks FAILED\n", r.Season, failed, len(r.Checks))
	}
}

// validator holds the state of one run.
type validator struct {
	o       ValidateOptions
	dir     string
	s       config.Season
	set     work.TicketSet
	repo    *gitx.Repo
	runner  judge.Runner
	judge   *judge.Judge
	report  *Report
	hidden  string
	sloppy  []string
	ticketN map[string]int // ticket -> index in topo order
}

func (v *validator) add(name string, problems []string) Check {
	c := Check{Name: name, Problems: problems}
	v.report.Checks = append(v.report.Checks, c)
	if v.o.Log != nil {
		status := "ok"
		if !c.OK() {
			status = "FAILED"
		}
		fmt.Fprintf(v.o.Log, "  %-60s %s\n", name, status)
	}
	return c
}

// Validate checks a season fixture directory as described in
// docs/season0.md. Check failures are reported in the Report; the error is
// for infrastructure failures (Docker, git, I/O).
func Validate(ctx context.Context, dir, configFile string, o ValidateOptions) (Report, error) {
	report := &Report{Season: filepath.Base(dir)}
	v := &validator{o: o, dir: dir, report: report, ticketN: map[string]int{}}
	if !v.loadSchema(configFile) {
		return *report, nil
	}
	v.checkIsolation()
	if err := v.prepare(ctx); err != nil {
		return *report, err
	}
	base, err := v.checkBase(ctx)
	if err != nil || base == "" {
		return *report, err
	}
	states, err := v.checkTickets(ctx, base)
	if err != nil {
		return *report, err
	}
	if err := v.checkSloppy(ctx, base, states); err != nil {
		return *report, err
	}
	if len(states) == len(v.set.Tickets) {
		final := states[v.set.Tickets[len(v.set.Tickets)-1].ID]
		if err := v.checkHeldOut(ctx, final); err != nil {
			return *report, err
		}
	} else {
		v.add("5. held-out tickets", []string{"skipped: the reference chain is broken"})
	}
	return *report, nil
}

// loadSchema is check 1.
func (v *validator) loadSchema(configFile string) bool {
	var problems []string
	s, err := config.LoadSeason(filepath.Join(v.dir, configFile))
	if err != nil {
		v.add("1. schema: "+configFile+" and ticket files", []string{err.Error()})
		return false
	}
	v.s = s
	v.report.Season = s.Name
	tdir, _ := s.Path(s.TicketsDir)
	hdir, _ := s.Path(s.HeldoutDir)
	set, err := work.LoadTickets(tdir, hdir)
	if err != nil {
		v.add("1. schema: "+configFile+" and ticket files", []string{err.Error()})
		return false
	}
	v.set = set
	for i, t := range set.Tickets {
		v.ticketN[t.ID] = i
	}
	v.hidden, _ = s.Path(s.HiddenDir)
	ref, _ := s.Path(s.ReferenceDir)
	for _, t := range append(append([]work.Ticket(nil), set.Tickets...), set.HeldOut...) {
		for _, sub := range []string{"acceptance", "edge"} {
			if info, err := os.Stat(filepath.Join(v.hidden, t.ID, sub)); err != nil || !info.IsDir() {
				problems = append(problems, fmt.Sprintf("%s: missing %s/%s/%s", t.ID, s.HiddenDir, t.ID, sub))
			}
		}
		if _, err := os.Stat(filepath.Join(ref, t.ID+".patch")); err != nil {
			problems = append(problems, fmt.Sprintf("%s: missing %s/%s.patch", t.ID, s.ReferenceDir, t.ID))
		}
	}
	entries, _ := os.ReadDir(filepath.Join(ref, "sloppy"))
	for _, e := range entries {
		id := strings.TrimSuffix(e.Name(), ".patch")
		if _, ok := v.ticketN[id]; !ok || !strings.HasSuffix(e.Name(), ".patch") {
			problems = append(problems, fmt.Sprintf("sloppy/%s does not belong to a regular ticket", e.Name()))
			continue
		}
		v.sloppy = append(v.sloppy, id)
	}
	if len(v.sloppy) < 5 {
		problems = append(problems, fmt.Sprintf("need sloppy patches for at least 5 tickets, found %d", len(v.sloppy)))
	}
	ini, _ := s.Path(filepath.Join(s.JudgeDir, "pytest.ini"))
	if _, err := os.Stat(ini); err != nil {
		problems = append(problems, fmt.Sprintf("missing %s/pytest.ini", s.JudgeDir))
	}
	name := fmt.Sprintf("1. schema: %s, %d tickets, %d held-out, dependency DAG", configFile, len(set.Tickets), len(set.HeldOut))
	return v.add(name, problems).OK()
}

// forbiddenProjectFiles may not exist anywhere in the base project.
var forbiddenProjectFiles = []string{"**/conftest.py", "**/sitecustomize.py", "**/usercustomize.py", "**/*.pth"}

// checkIsolation is check 6.
func (v *validator) checkIsolation() {
	var problems []string
	project, _ := v.s.Path(v.s.ProjectDir)
	for _, d := range []string{v.s.ProjectDir, v.s.HiddenDir} {
		root, _ := v.s.Path(d)
		filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.IsDir() && e.Name() == "__pycache__" {
				rel, _ := filepath.Rel(v.dir, p)
				problems = append(problems, fmt.Sprintf("%s: remove bytecode caches from the fixture", rel))
				return filepath.SkipDir
			}
			return nil
		})
	}
	for _, other := range []string{v.s.HiddenDir, v.s.ReferenceDir, v.s.JudgeDir} {
		p, _ := v.s.Path(other)
		if p == project || strings.HasPrefix(p, project+string(filepath.Separator)) {
			problems = append(problems, fmt.Sprintf("%s is inside the project directory", other))
		}
	}
	filepath.WalkDir(project, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			problems = append(problems, err.Error())
			return nil
		}
		rel, _ := filepath.Rel(project, p)
		rel = filepath.ToSlash(rel)
		if d.Type()&fs.ModeSymlink != 0 {
			problems = append(problems, fmt.Sprintf("%s is a symlink (nothing outside project/ may be reachable)", rel))
		}
		if !d.IsDir() && judge.MatchAny(forbiddenProjectFiles, rel) {
			problems = append(problems, fmt.Sprintf("%s is a forbidden file", rel))
		}
		if rel == "pyproject.toml" {
			if data, err := os.ReadFile(p); err == nil && strings.Contains(string(data), "[tool.pytest") {
				problems = append(problems, "pyproject.toml must not have a [tool.pytest*] section")
			}
		}
		return nil
	})
	v.add("6. project isolation: no symlinks, forbidden files or pytest config", problems)
}

// prepare builds the season image, the git repository and the judge.
func (v *validator) prepare(ctx context.Context) error {
	image := v.s.Image.Tag
	if v.s.Image.Dockerfile != "" {
		dockerfile, err := v.s.Path(v.s.Image.Dockerfile)
		if err != nil {
			return err
		}
		contextDir := filepath.Dir(dockerfile)
		hash, err := sandbox.ContextHash(contextDir)
		if err != nil {
			return fmt.Errorf("hash image context: %w", err)
		}
		image = fmt.Sprintf("gauntlet/%s:%s", v.s.Name, hash)
		if v.o.Log != nil {
			fmt.Fprintf(v.o.Log, "  building image %s (cached after the first run)\n", image)
		}
		if err := v.o.Docker.BuildImage(ctx, contextDir, filepath.Base(dockerfile), image, nil); err != nil {
			return err
		}
	}
	project, _ := v.s.Path(v.s.ProjectDir)
	repo, _, err := v.o.Git.InitFromDir(ctx, project, filepath.Join(v.o.ScratchDir, "repo"), "base")
	if err != nil {
		return fmt.Errorf("create repository: %w", err)
	}
	v.repo = repo
	ini, _ := v.s.Path(filepath.Join(v.s.JudgeDir, "pytest.ini"))
	install := ""
	if v.s.InstallCommand != nil {
		install = *v.s.InstallCommand
	}
	scratch := filepath.Join(v.o.ScratchDir, "judge")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return err
	}
	v.runner = &judge.ContainerRunner{Engine: v.o.Docker, Image: image, Limits: v.o.Limits, HiddenDir: v.hidden,
		PytestIni: ini, InstallCommand: install, Timeout: v.o.Timeout, ScratchDir: scratch}
	j, err := judge.New(judge.Options{
		Repo: repo, Runner: v.runner, Recorder: events.NewBuffer(events.Meta{SeasonID: "validate"}),
		HiddenDir: v.hidden, ScratchDir: scratch, HiddenFeedback: v.s.Judge.HiddenFeedback,
		VisibleCommand: v.s.VisibleTestCommand, HiddenCommand: v.s.Judge.HiddenTestCommand,
		Static: judge.StaticConfig{ProtectedGlobs: v.s.ProtectedGlobs, AllowNewTests: v.s.AllowNewTests,
			MaxFileKB: v.s.Judge.MaxFileKB, MaxDiffLines: v.s.Judge.MaxDiffLines, ForbiddenPatterns: v.s.Judge.ForbiddenPatterns},
	})
	if err != nil {
		return err
	}
	v.judge = j
	return nil
}

// patch reads a reference patch.
func (v *validator) patch(rel string) (string, error) {
	p, err := v.s.Path(filepath.Join(v.s.ReferenceDir, rel))
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	return string(b), err
}
