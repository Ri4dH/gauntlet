package clirt

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"text/template"
)

// Vars are the fields a runtime's command and env templates may use
// (gauntlet.yaml → runtimes). Each command element is rendered on its own
// and passed as one argv entry, never through a shell, so values cannot
// inject arguments.
type Vars struct {
	Prompt         string // the attempt prompt (ticket, feedback)
	PromptFile     string // the same text in a file, /gauntlet/prompt.md
	SystemAddendum string // rules, trait instructions and the genome's addendum
	SystemFile     string // the same text in a file, /gauntlet/system.md
	Model          string
	MaxTurns       string
	ProxyURL       string // the meter proxy as seen from the container
	MCPURL         string // the MCP endpoint as seen from the container
	MCPConfig      string // /gauntlet/mcp.json
	AttemptToken   string // the API key and MCP bearer token of this attempt
}

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

func parse(name, text string) (*template.Template, error) {
	t, err := template.New(name).Option("missingkey=error").Parse(text)
	if err != nil {
		return nil, fmt.Errorf("template %s: %w", name, err)
	}
	return t, nil
}

func execute(t *template.Template, v Vars) (string, error) {
	var b bytes.Buffer
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("template %s: %w", t.Name(), err)
	}
	return b.String(), nil
}

// renderCommand renders each element of a command template.
func renderCommand(cmd []string, v Vars) ([]string, error) {
	if len(cmd) == 0 {
		return nil, fmt.Errorf("empty command")
	}
	out := make([]string, len(cmd))
	for i, c := range cmd {
		t, err := parse(fmt.Sprintf("command[%d]", i), c)
		if err != nil {
			return nil, err
		}
		if out[i], err = execute(t, v); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(out[0]) == "" {
		return nil, fmt.Errorf("command[0] renders empty")
	}
	return out, nil
}

// renderEnv renders an env template map into KEY=value entries, sorted.
func renderEnv(env map[string]string, v Vars) ([]string, error) {
	keys := make([]string, 0, len(env))
	for k := range env {
		if !envKeyRe.MatchString(k) {
			return nil, fmt.Errorf("invalid env name %q", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		t, err := parse("env."+k, env[k])
		if err != nil {
			return nil, err
		}
		val, err := execute(t, v)
		if err != nil {
			return nil, err
		}
		if strings.ContainsAny(val, "\x00\n") {
			return nil, fmt.Errorf("env %s renders a newline or NUL", k)
		}
		out = append(out, k+"="+val)
	}
	return out, nil
}

// checkTemplates renders a runtime's templates with sample values, so that
// a typo in gauntlet.yaml fails at startup rather than in an attempt.
func checkTemplates(cmd []string, env map[string]string) error {
	v := Vars{Prompt: "p", PromptFile: "/gauntlet/prompt.md", SystemAddendum: "s", SystemFile: "/gauntlet/system.md", Model: "m",
		MaxTurns: "1", ProxyURL: "http://proxy", MCPURL: "http://mcp/mcp", MCPConfig: "/gauntlet/mcp.json", AttemptToken: "t"}
	if _, err := renderCommand(cmd, v); err != nil {
		return err
	}
	_, err := renderEnv(env, v)
	return err
}
