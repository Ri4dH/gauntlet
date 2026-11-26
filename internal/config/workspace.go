package config

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Workspace is workspace.yaml (docs/workspace.md).
type Workspace struct {
	Repo                 string           `yaml:"repo" json:"repo"`
	BaseBranch           string           `yaml:"base_branch" json:"base_branch"`
	IntegrationBranch    string           `yaml:"integration_branch" json:"integration_branch"`
	Image                Image            `yaml:"image" json:"image"`
	InstallCommand       *string          `yaml:"install_command" json:"install_command"`
	TestCommand          string           `yaml:"test_command" json:"test_command"`
	TestCommandPatterns  []string         `yaml:"test_command_patterns" json:"test_command_patterns"`
	ClaimCommandTemplate string           `yaml:"claim_command_template" json:"claim_command_template"`
	ProtectedGlobs       []string         `yaml:"protected_globs" json:"protected_globs"`
	AllowNewTests        bool             `yaml:"allow_new_tests" json:"allow_new_tests"`
	RequireUserApproval  bool             `yaml:"require_user_approval" json:"require_user_approval"`
	Judge                Judge            `yaml:"judge" json:"judge"`
	Seed                 int64            `yaml:"seed" json:"seed"`
	Budget               WorkspaceBudget  `yaml:"budget" json:"budget"`
	Economy              Economy          `yaml:"economy" json:"economy"`
	Evolution            Evolution        `yaml:"evolution" json:"evolution"`
	Population           Population       `yaml:"population" json:"population"`
	TicketWriterModel    string           `yaml:"ticket_writer_model" json:"ticket_writer_model"`
	Prices               map[string]Price `yaml:"prices" json:"prices"`

	// Dir is the directory containing workspace.yaml; set by LoadWorkspace.
	Dir string `yaml:"-" json:"-"`
}

// WorkspaceBudget is the Workspace budget section.
type WorkspaceBudget struct {
	MaxUSD           float64 `yaml:"max_usd" json:"max_usd"`
	PerRequestMaxUSD float64 `yaml:"per_request_max_usd" json:"per_request_max_usd"`
}

// DefaultWorkspace returns workspace.yaml defaults.
func DefaultWorkspace() Workspace {
	return Workspace{
		BaseBranch:           "main",
		IntegrationBranch:    "gauntlet/integration",
		TestCommandPatterns:  []string{"pytest", "npm test", "go test"},
		ClaimCommandTemplate: "pytest -q --junitxml=/out/claim.xml {file}",
		ProtectedGlobs:       []string{"tests/**", ".github/**", "**/conftest.py"},
		AllowNewTests:        true,
		RequireUserApproval:  true,
		Judge:                DefaultJudge(),
		Seed:                 1,
		Economy:              DefaultEconomy(),
		Evolution:            DefaultEvolution(),
	}
}

// LoadWorkspace reads and validates workspace.yaml.
func LoadWorkspace(path string) (Workspace, error) {
	data, err := readFile(path)
	if err != nil {
		return Workspace{}, fmt.Errorf("read %s: %w", path, err)
	}
	w, err := ParseWorkspace(data, path)
	if err != nil {
		return Workspace{}, err
	}
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return Workspace{}, fmt.Errorf("resolve %s: %w", path, err)
	}
	w.Dir = dir
	return w, nil
}

// ParseWorkspace decodes and validates workspace.yaml content.
func ParseWorkspace(data []byte, name string) (Workspace, error) {
	w := DefaultWorkspace()
	if err := decodeStrict(data, &w); err != nil {
		return Workspace{}, fmt.Errorf("parse %s: %w", name, err)
	}
	if err := w.Validate(); err != nil {
		return Workspace{}, fmt.Errorf("%s: %w", name, err)
	}
	return w, nil
}

// Validate checks workspace.yaml on its own.
func (w Workspace) Validate() error {
	var p problems
	if !filepath.IsAbs(w.Repo) {
		p.add("repo", "must be an absolute path to a git repository")
	}
	for k, v := range map[string]string{"base_branch": w.BaseBranch, "integration_branch": w.IntegrationBranch} {
		if !validBranch(v) {
			p.add(k, "invalid branch name %q", v)
		}
	}
	if w.BaseBranch == w.IntegrationBranch {
		p.add("integration_branch", "must differ from base_branch")
	}
	validateImage(&p, w.Image)
	if !strings.Contains(w.TestCommand, "/out/report.xml") {
		p.add("test_command", "must write JUnit XML to /out/report.xml")
	}
	if !strings.Contains(w.ClaimCommandTemplate, "{file}") {
		p.add("claim_command_template", "must contain {file}")
	}
	if w.InstallCommand != nil && strings.TrimSpace(*w.InstallCommand) == "" {
		p.add("install_command", "must be null or non-empty")
	}
	validateCommon(&p, w.TestCommandPatterns, w.ProtectedGlobs, w.Judge)
	if w.Budget.MaxUSD <= 0 {
		p.add("budget.max_usd", "must be > 0")
	}
	if w.Budget.PerRequestMaxUSD <= 0 || w.Budget.PerRequestMaxUSD > w.Budget.MaxUSD {
		p.add("budget.per_request_max_usd", "must be in (0, max_usd]")
	}
	if w.TicketWriterModel == "" {
		p.add("ticket_writer_model", "is required")
	}
	w.Economy.validate(&p)
	w.Evolution.validate(&p, w.Population.Size)
	w.Population.validate(&p, w.Evolution.ModelPool, w.Evolution.MaxAddendumChars)
	validatePrices(&p, "prices", w.Prices)
	return p.err("workspace config")
}

// ValidateWorkspace runs cross-file checks against gauntlet.yaml.
func ValidateWorkspace(g Global, w Workspace) error {
	prices := MergedPrices(g.Prices, w.Prices)
	var p problems
	models := append([]string{w.Evolution.MutatorModel, w.TicketWriterModel}, w.Evolution.ModelPool...)
	for _, seed := range w.Population.Seeds {
		models = append(models, seed.Model)
	}
	checkModels(&p, g, prices, models)
	return p.err("workspace config (with gauntlet.yaml)")
}

// validBranch is a conservative subset of git's ref-name rules.
func validBranch(b string) bool {
	if b == "" || len(b) > 200 || strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") ||
		strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".lock") || strings.Contains(b, "..") ||
		strings.Contains(b, "//") || strings.Contains(b, "@{") {
		return false
	}
	for _, r := range b {
		if r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) {
			return false
		}
	}
	return true
}
