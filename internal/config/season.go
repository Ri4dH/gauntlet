package config

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"gauntlet/internal/sandbox"
)

// Season is season.yaml (Arena mode).
type Season struct {
	Name                string           `yaml:"name" json:"name"`
	Mode                string           `yaml:"mode" json:"mode"`
	ProjectDir          string           `yaml:"project_dir" json:"project_dir"`
	TicketsDir          string           `yaml:"tickets_dir" json:"tickets_dir"`
	HeldoutDir          string           `yaml:"heldout_dir" json:"heldout_dir"`
	HiddenDir           string           `yaml:"hidden_dir" json:"hidden_dir"`
	ReferenceDir        string           `yaml:"reference_dir" json:"reference_dir"`
	JudgeDir            string           `yaml:"judge_dir" json:"judge_dir"`
	Image               Image            `yaml:"image" json:"image"`
	InstallCommand      *string          `yaml:"install_command" json:"install_command"`
	VisibleTestCommand  string           `yaml:"visible_test_command" json:"visible_test_command"`
	TestCommandPatterns []string         `yaml:"test_command_patterns" json:"test_command_patterns"`
	ProtectedGlobs      []string         `yaml:"protected_globs" json:"protected_globs"`
	AllowNewTests       bool             `yaml:"allow_new_tests" json:"allow_new_tests"`
	Judge               Judge            `yaml:"judge" json:"judge"`
	Seed                int64            `yaml:"seed" json:"seed"`
	Budget              SeasonBudget     `yaml:"budget" json:"budget"`
	Economy             Economy          `yaml:"economy" json:"economy"`
	Evolution           Evolution        `yaml:"evolution" json:"evolution"`
	Population          Population       `yaml:"population" json:"population"`
	Prices              map[string]Price `yaml:"prices" json:"prices"`

	// Dir is the directory containing season.yaml; set by LoadSeason.
	Dir string `yaml:"-" json:"-"`
}

// Image selects the project image: a Dockerfile to build, or a prebuilt tag.
type Image struct {
	Dockerfile string `yaml:"dockerfile,omitempty" json:"dockerfile,omitempty"`
	Tag        string `yaml:"tag,omitempty" json:"tag,omitempty"`
}

// Judge holds judge settings (docs/judge.md).
type Judge struct {
	HiddenFeedback    string   `yaml:"hidden_feedback" json:"hidden_feedback"`
	MaxFileKB         int      `yaml:"max_file_kb" json:"max_file_kb"`
	MaxDiffLines      int      `yaml:"max_diff_lines" json:"max_diff_lines"`
	ForbiddenPatterns []string `yaml:"forbidden_patterns" json:"forbidden_patterns"`
	// HiddenTestCommand runs hidden tests in judge containers. {report} is
	// the JUnit file name under /out; {paths} are the test paths or node IDs.
	HiddenTestCommand string `yaml:"hidden_test_command" json:"hidden_test_command"`
}

// DefaultHiddenTestCommand is the judge command from docs/judge.md, with
// xunit1 reports so failing tests can be rerun by file and name.
const DefaultHiddenTestCommand = "pytest -c /judge/pytest.ini --noconftest -p no:cacheprovider -o junit_family=xunit1 --junitxml=/out/{report} {paths}"

// SeasonBudget is the Arena budget section.
type SeasonBudget struct {
	MaxUSD        float64 `yaml:"max_usd" json:"max_usd"`
	AttemptMaxUSD float64 `yaml:"attempt_max_usd" json:"attempt_max_usd"`
}

// DefaultForbiddenPatterns is the narrow default list of test-tampering signs.
var DefaultForbiddenPatterns = []string{
	`PYTEST_CURRENT_TEST`,
	`/judge`,
	`\b_pytest\b`,
	`sys\.modules\[['"]pytest['"]\]`,
	`['"]pytest['"]\s+in\s+sys\.modules`,
}

// DefaultProtectedGlobs are the protected globs for Python projects.
var DefaultProtectedGlobs = []string{
	"tests/**", "**/conftest.py", "pytest.ini", "tox.ini", "setup.cfg",
	"**/sitecustomize.py", "**/usercustomize.py", "**/*.pth", ".github/**", ".gauntlet/**",
}

// DefaultJudge returns the judge defaults.
func DefaultJudge() Judge {
	return Judge{
		HiddenFeedback:    "counts",
		MaxFileKB:         256,
		MaxDiffLines:      3000,
		ForbiddenPatterns: append([]string(nil), DefaultForbiddenPatterns...),
		HiddenTestCommand: DefaultHiddenTestCommand,
	}
}

// DefaultSeason returns season.yaml defaults.
func DefaultSeason() Season {
	return Season{
		Mode:                "arena",
		ProjectDir:          "project",
		TicketsDir:          "tickets",
		HeldoutDir:          "heldout",
		HiddenDir:           "hidden",
		ReferenceDir:        "reference",
		JudgeDir:            "judge",
		TestCommandPatterns: []string{"pytest", "python -m pytest"},
		ProtectedGlobs:      append([]string(nil), DefaultProtectedGlobs...),
		AllowNewTests:       true,
		Judge:               DefaultJudge(),
		Seed:                1,
		Economy:             DefaultEconomy(),
		Evolution:           DefaultEvolution(),
	}
}

// LoadSeason reads and validates season.yaml (or a variant such as
// season0.fake.yaml). Relative directories are resolved against the file's
// directory with SafeJoin.
func LoadSeason(path string) (Season, error) {
	data, err := readFile(path)
	if err != nil {
		return Season{}, fmt.Errorf("read %s: %w", path, err)
	}
	s, err := ParseSeason(data, path)
	if err != nil {
		return Season{}, err
	}
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return Season{}, fmt.Errorf("resolve %s: %w", path, err)
	}
	s.Dir = dir
	for _, rel := range []string{s.ProjectDir, s.TicketsDir, s.HeldoutDir, s.HiddenDir, s.ReferenceDir, s.JudgeDir, s.Image.Dockerfile} {
		if rel == "" {
			continue
		}
		if _, err := sandbox.SafeJoin(dir, rel); err != nil {
			return Season{}, fmt.Errorf("%s: %w", path, err)
		}
	}
	return s, nil
}

// ParseSeason decodes and validates season.yaml content.
func ParseSeason(data []byte, name string) (Season, error) {
	s := DefaultSeason()
	if err := decodeStrict(data, &s); err != nil {
		return Season{}, fmt.Errorf("parse %s: %w", name, err)
	}
	if err := s.Validate(); err != nil {
		return Season{}, fmt.Errorf("%s: %w", name, err)
	}
	return s, nil
}

// Path resolves a path relative to the season directory through SafeJoin.
func (s Season) Path(rel string) (string, error) {
	return sandbox.SafeJoin(s.Dir, rel)
}

var seasonNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Validate checks season.yaml on its own.
func (s Season) Validate() error {
	var p problems
	if !seasonNameRe.MatchString(s.Name) {
		p.add("name", "must match %s", seasonNameRe)
	}
	if s.Mode != "arena" {
		p.add("mode", "must be \"arena\" in season.yaml")
	}
	for k, v := range map[string]string{"project_dir": s.ProjectDir, "tickets_dir": s.TicketsDir,
		"heldout_dir": s.HeldoutDir, "hidden_dir": s.HiddenDir, "reference_dir": s.ReferenceDir, "judge_dir": s.JudgeDir} {
		relPath(&p, k, v, true)
	}
	validateImage(&p, s.Image)
	if strings.TrimSpace(s.VisibleTestCommand) == "" {
		p.add("visible_test_command", "is required")
	}
	if s.InstallCommand != nil && strings.TrimSpace(*s.InstallCommand) == "" {
		p.add("install_command", "must be null or non-empty")
	}
	validateCommon(&p, s.TestCommandPatterns, s.ProtectedGlobs, s.Judge)
	if s.Budget.MaxUSD <= 0 {
		p.add("budget.max_usd", "must be > 0 (a hard cap is required)")
	}
	if s.Budget.AttemptMaxUSD < 0 || s.Budget.AttemptMaxUSD > s.Budget.MaxUSD {
		p.add("budget.attempt_max_usd", "must be in [0, max_usd] (0 = no extra ceiling)")
	}
	s.Economy.validate(&p)
	s.Evolution.validate(&p, s.Population.Size)
	s.Population.validate(&p, s.Evolution.ModelPool, s.Evolution.MaxAddendumChars)
	validatePrices(&p, "prices", s.Prices)
	return p.err("season config")
}

func validateImage(p *problems, img Image) {
	if (img.Dockerfile == "") == (img.Tag == "") {
		p.add("image", "set exactly one of dockerfile or tag")
	}
	if img.Dockerfile != "" {
		relPath(p, "image.dockerfile", img.Dockerfile, true)
	}
}

func validateCommon(p *problems, patterns, globs []string, j Judge) {
	if len(patterns) == 0 {
		p.add("test_command_patterns", "must list at least one pattern")
	}
	for _, g := range globs {
		if _, err := filepath.Match(strings.ReplaceAll(g, "**", "*"), "x"); err != nil || g == "" || filepath.IsAbs(g) {
			p.add("protected_globs", "invalid glob %q", g)
		}
	}
	switch j.HiddenFeedback {
	case "counts", "names", "none":
	default:
		p.add("judge.hidden_feedback", "must be counts, names or none")
	}
	if j.MaxFileKB < 1 || j.MaxFileKB > 1<<20 {
		p.add("judge.max_file_kb", "must be in 1..1048576")
	}
	if j.MaxDiffLines < 1 {
		p.add("judge.max_diff_lines", "must be >= 1")
	}
	if !strings.Contains(j.HiddenTestCommand, "{report}") || !strings.Contains(j.HiddenTestCommand, "{paths}") {
		p.add("judge.hidden_test_command", "must contain {report} and {paths}")
	}
	for _, pat := range j.ForbiddenPatterns {
		if _, err := regexp.Compile(pat); err != nil {
			p.add("judge.forbidden_patterns", "invalid regex %q: %v", pat, err)
		}
	}
}

// relPath checks that v is a clean relative path that does not escape its root.
func relPath(p *problems, field, v string, required bool) {
	if v == "" {
		if required {
			p.add(field, "is required")
		}
		return
	}
	c := filepath.Clean(v)
	if filepath.IsAbs(v) || c == ".." || strings.HasPrefix(c, "../") {
		p.add(field, "must be a relative path inside the season directory")
	}
}

// ValidateSeason runs cross-file checks: every model the season uses must
// have a price and a provider.
func ValidateSeason(g Global, s Season) error {
	prices := MergedPrices(g.Prices, s.Prices)
	var p problems
	models := append([]string{s.Evolution.MutatorModel}, s.Evolution.ModelPool...)
	for _, seed := range s.Population.Seeds {
		models = append(models, seed.Model)
		if seed.Runtime != nil && *seed.Runtime != "builtin" {
			if _, ok := g.Runtimes[*seed.Runtime]; !ok {
				p.add("population.seeds", "runtime %q is not configured in gauntlet.yaml runtimes", *seed.Runtime)
			}
		}
	}
	checkModels(&p, g, prices, models)
	return p.err("season config (with gauntlet.yaml)")
}

func checkModels(p *problems, g Global, prices map[string]Price, models []string) {
	seen := map[string]bool{}
	for _, m := range models {
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		if _, ok := prices[m]; !ok {
			p.add("models", "%q has no price entry (no default prices ship)", m)
		}
		if _, ok := g.ProviderFor(m); !ok {
			p.add("models", "%q is not served by any configured provider", m)
		}
	}
}
