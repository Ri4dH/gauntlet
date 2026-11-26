package config

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Provider kinds understood by internal/llm.
const (
	KindAnthropic    = "anthropic"
	KindOpenAI       = "openai"
	KindOpenAICompat = "openaicompat"
	KindFake         = "fake"
)

// FakeModelPrefix marks models served by the deterministic fake provider.
const FakeModelPrefix = "fake-"

// Global is gauntlet.yaml.
type Global struct {
	DataDir       string             `yaml:"data_dir" json:"data_dir"`
	Providers     []Provider         `yaml:"providers" json:"providers"`
	Prices        map[string]Price   `yaml:"prices" json:"prices"`
	ModelFamilies map[string]string  `yaml:"model_families" json:"model_families"`
	FamilyColors  map[string]string  `yaml:"family_colors" json:"family_colors"`
	Runtimes      map[string]Runtime `yaml:"runtimes" json:"runtimes"`
	Sandbox       Sandbox            `yaml:"sandbox" json:"sandbox"`
	API           API                `yaml:"api" json:"api"`
}

// Provider is one upstream model API. The key is read from the environment
// variable named by APIKeyEnv; keys never appear in config files.
type Provider struct {
	Name      string   `yaml:"name" json:"name"`
	Kind      string   `yaml:"kind" json:"kind"`
	BaseURL   string   `yaml:"base_url" json:"base_url"`
	APIKeyEnv string   `yaml:"api_key_env" json:"api_key_env"`
	Models    []string `yaml:"models" json:"models"`
}

// Price is the price entry for one model.
type Price struct {
	USDPerMTok TokenPrices `yaml:"usd_per_mtok" json:"usd_per_mtok"`
}

// TokenPrices are USD per million tokens for each token class.
type TokenPrices struct {
	Input      float64 `yaml:"input" json:"input"`
	Output     float64 `yaml:"output" json:"output"`
	CacheRead  float64 `yaml:"cache_read" json:"cache_read"`
	CacheWrite float64 `yaml:"cache_write" json:"cache_write"`
}

// Runtime is the template for a CLI runtime (claude-code, codex).
type Runtime struct {
	CLIImage           string            `yaml:"cli_image" json:"cli_image"`
	Command            []string          `yaml:"command" json:"command"`
	Env                map[string]string `yaml:"env" json:"env"`
	ProgressParser     string            `yaml:"progress_parser" json:"progress_parser"`
	AllowedExtraModels []string          `yaml:"allowed_extra_models" json:"allowed_extra_models"`
}

// Sandbox holds container limits.
type Sandbox struct {
	MaxParallel    int      `yaml:"max_parallel" json:"max_parallel"`
	CPUs           float64  `yaml:"cpus" json:"cpus"`
	Memory         ByteSize `yaml:"memory" json:"memory"`
	PidsLimit      int64    `yaml:"pids_limit" json:"pids_limit"`
	AttemptTimeout Duration `yaml:"attempt_timeout" json:"attempt_timeout"`
	JudgeTimeout   Duration `yaml:"judge_timeout" json:"judge_timeout"`
}

// API holds HTTP server settings.
type API struct {
	Listen       string `yaml:"listen" json:"listen"`
	AuthTokenEnv string `yaml:"auth_token_env" json:"auth_token_env"`
}

// DefaultFamilyColors are used for families without a configured color.
var DefaultFamilyColors = map[string]string{
	"anthropic": "#e07b39",
	"openai":    "#3fa45b",
	"google":    "#3b7dd8",
	"other":     "#8a8a8a",
}

// DefaultGlobal returns gauntlet.yaml defaults.
func DefaultGlobal() Global {
	return Global{
		DataDir:       ".gauntlet",
		Prices:        map[string]Price{},
		ModelFamilies: map[string]string{},
		FamilyColors:  map[string]string{},
		Runtimes:      map[string]Runtime{},
		Sandbox: Sandbox{
			MaxParallel:    4,
			CPUs:           1,
			Memory:         1 << 30,
			PidsLimit:      256,
			AttemptTimeout: Duration(15 * time.Minute),
			JudgeTimeout:   Duration(5 * time.Minute),
		},
		API: API{Listen: "127.0.0.1:7420"},
	}
}

// LoadGlobal reads and validates gauntlet.yaml.
func LoadGlobal(path string) (Global, error) {
	data, err := readFile(path)
	if err != nil {
		return Global{}, fmt.Errorf("read %s: %w", path, err)
	}
	return ParseGlobal(data, path)
}

// ParseGlobal decodes and validates gauntlet.yaml content. name is used in errors.
func ParseGlobal(data []byte, name string) (Global, error) {
	g := DefaultGlobal()
	if err := decodeStrict(data, &g); err != nil {
		return Global{}, fmt.Errorf("parse %s: %w", name, err)
	}
	if err := g.Validate(); err != nil {
		return Global{}, fmt.Errorf("%s: %w", name, err)
	}
	return g, nil
}

var (
	envNameRe  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	nameRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
	modelIDRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,127}$`)
	colorRe    = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	runtimeIDs = map[string]bool{"builtin": true, "claude-code": true, "codex": true}
)

// Validate checks gauntlet.yaml on its own. Cross-file checks live in
// ValidateSeason / ValidateWorkspace.
func (g Global) Validate() error {
	var p problems
	if strings.TrimSpace(g.DataDir) == "" {
		p.add("data_dir", "must not be empty")
	}
	seen := map[string]bool{}
	served := map[string]string{}
	for i, pr := range g.Providers {
		f := fmt.Sprintf("providers[%d]", i)
		if !nameRe.MatchString(pr.Name) {
			p.add(f+".name", "must match %s", nameRe)
		}
		if seen[pr.Name] {
			p.add(f+".name", "duplicate provider %q", pr.Name)
		}
		seen[pr.Name] = true
		switch pr.Kind {
		case KindAnthropic, KindOpenAI:
		case KindOpenAICompat:
			if pr.BaseURL == "" {
				p.add(f+".base_url", "is required for kind openaicompat")
			}
		case KindFake:
			p.add(f+".kind", "fake is built in for models named fake-*; do not configure it")
		default:
			p.add(f+".kind", "unknown kind %q", pr.Kind)
		}
		if pr.BaseURL != "" && !strings.HasPrefix(pr.BaseURL, "http://") && !strings.HasPrefix(pr.BaseURL, "https://") {
			p.add(f+".base_url", "must start with http:// or https://")
		}
		if pr.APIKeyEnv != "" && !envNameRe.MatchString(pr.APIKeyEnv) {
			p.add(f+".api_key_env", "must be an environment variable NAME, not a key")
		}
		if pr.APIKeyEnv == "" && pr.Kind != KindOpenAICompat {
			p.add(f+".api_key_env", "is required for kind %s", pr.Kind)
		}
		for _, m := range pr.Models {
			if !modelIDRe.MatchString(m) {
				p.add(f+".models", "invalid model id %q", m)
			}
			if strings.HasPrefix(m, FakeModelPrefix) {
				p.add(f+".models", "%q: fake-* models are reserved for the fake provider", m)
			}
			if other, dup := served[m]; dup {
				p.add(f+".models", "model %q is already served by provider %q", m, other)
			}
			served[m] = pr.Name
			if _, ok := g.Prices[m]; !ok {
				p.add(f+".models", "model %q has no price entry (no default prices ship)", m)
			}
		}
	}
	validatePrices(&p, "prices", g.Prices)
	for m, fam := range g.ModelFamilies {
		if !nameRe.MatchString(fam) {
			p.add("model_families."+m, "invalid family name %q", fam)
		}
	}
	for fam, c := range g.FamilyColors {
		if !colorRe.MatchString(c) {
			p.add("family_colors."+fam, "must be a #rrggbb color")
		}
	}
	for name, rt := range g.Runtimes {
		f := "runtimes." + name
		if !runtimeIDs[name] || name == "builtin" {
			p.add(f, "unknown CLI runtime (allowed: claude-code, codex)")
		}
		if len(rt.Command) == 0 {
			p.add(f+".command", "must not be empty")
		}
		if rt.ProgressParser == "" {
			p.add(f+".progress_parser", "is required")
		}
	}
	s := g.Sandbox
	if s.MaxParallel < 1 || s.MaxParallel > 64 {
		p.add("sandbox.max_parallel", "must be in 1..64")
	}
	if s.CPUs <= 0 || s.CPUs > 64 {
		p.add("sandbox.cpus", "must be in (0, 64]")
	}
	if s.Memory < 64<<20 {
		p.add("sandbox.memory", "must be at least 64m")
	}
	if s.PidsLimit < 16 {
		p.add("sandbox.pids_limit", "must be at least 16")
	}
	if s.AttemptTimeout.Std() < time.Second || s.JudgeTimeout.Std() < time.Second {
		p.add("sandbox", "attempt_timeout and judge_timeout must be at least 1s")
	}
	if g.API.Listen == "" {
		p.add("api.listen", "must not be empty")
	}
	if g.API.AuthTokenEnv != "" && !envNameRe.MatchString(g.API.AuthTokenEnv) {
		p.add("api.auth_token_env", "must be an environment variable NAME")
	}
	return p.err("gauntlet.yaml")
}

func validatePrices(p *problems, field string, prices map[string]Price) {
	for m, pr := range prices {
		if !modelIDRe.MatchString(m) {
			p.add(field, "invalid model id %q", m)
		}
		u := pr.USDPerMTok
		if u.Input < 0 || u.Output < 0 || u.CacheRead < 0 || u.CacheWrite < 0 {
			p.add(field+"."+m, "prices must be >= 0")
		}
		if u.Input > 10000 || u.Output > 10000 || u.CacheRead > 10000 || u.CacheWrite > 10000 {
			p.add(field+"."+m, "price above $10000 per million tokens looks like a mistake")
		}
	}
}

// Family returns the configured family for a model, or "other".
func (g Global) Family(model string) string {
	if f, ok := g.ModelFamilies[model]; ok {
		return f
	}
	if strings.HasPrefix(model, FakeModelPrefix) {
		return "fake"
	}
	return "other"
}

// FamilyColor returns the display color for a family.
func (g Global) FamilyColor(family string) string {
	if c, ok := g.FamilyColors[family]; ok {
		return c
	}
	if c, ok := DefaultFamilyColors[family]; ok {
		return c
	}
	return DefaultFamilyColors["other"]
}

// ProviderFor returns the provider serving model, or false. fake-* models
// are served by the built-in fake provider and return a synthetic entry.
func (g Global) ProviderFor(model string) (Provider, bool) {
	if strings.HasPrefix(model, FakeModelPrefix) {
		return Provider{Name: "fake", Kind: KindFake}, true
	}
	for _, pr := range g.Providers {
		for _, m := range pr.Models {
			if m == model {
				return pr, true
			}
		}
	}
	return Provider{}, false
}

// MergedPrices returns global prices overlaid with season-level overrides.
func MergedPrices(global, override map[string]Price) map[string]Price {
	out := make(map[string]Price, len(global)+len(override))
	for k, v := range global {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}
