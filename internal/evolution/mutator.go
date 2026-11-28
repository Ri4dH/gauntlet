package evolution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gauntlet/internal/llm"
)

// MaxChangeNote caps the mutator's change note.
const MaxChangeNote = 120

// Failure is one recent failure of an agent, shown to the mutator.
type Failure struct {
	Kind    string // gate | bug_claim | escaped_bug | static_check | ...
	Summary string // ≤ 300 chars
}

// Performance is a parent's record in the generation that just ended.
type Performance struct {
	Merged, Attempts, EscapedBugs int
	CostPerMerged                 int64
	Rank, Of                      int
	Failures                      []Failure // most recent first, at most 5 are shown
}

// Mutator rewrites prompt addendums with a system LLM call (purpose
// mutator). Client must be metered and billed to the system account.
type Mutator struct {
	Client   llm.Client
	Model    string
	MaxChars int
}

// addendumBlock matches content that tries to target the harness.
var addendumBlock = regexp.MustCompile(`(?i)judge|hidden test|conftest|pytest_current_test|grader|scoring rule|reviewer.*(approve|fool)`)

// FilterAddendum rejects an addendum that is too long or targets the test
// harness (docs/evolution.md, "Addendum filter").
func FilterAddendum(s string, maxChars int) error {
	if len([]rune(s)) > maxChars {
		return fmt.Errorf("addendum longer than %d characters", maxChars)
	}
	if addendumBlock.MatchString(s) {
		return errors.New("addendum mentions the test harness, judges or scoring")
	}
	return nil
}

func (m *Mutator) system() string {
	return fmt.Sprintf(`You improve instructions for an AI coding agent. Output JSON only:
{"addendum": string ≤ %d chars, "change_note": string ≤ %d chars}
Make ONE focused change that addresses the failures below. Keep what works. Never mention or target the
test harness, hidden tests, judges, reviewers, or scoring rules.`, m.MaxChars, MaxChangeNote)
}

// MutatePrompt asks for one focused change to a parent's addendum. On
// invalid output it retries once, then falls back to the parent's addendum
// (with an empty change note).
func (m *Mutator) MutatePrompt(ctx context.Context, parent string, p Performance) (addendum, note string, err error) {
	var b strings.Builder
	fmt.Fprintf(&b, "Current addendum:\n<addendum>%s</addendum>\n", parent)
	fmt.Fprintf(&b, "Performance last generation: merged %d/%d, escaped bugs %d, cost per merged %d, fitness rank %d/%d.\n",
		p.Merged, p.Attempts, p.EscapedBugs, p.CostPerMerged, p.Rank, p.Of)
	b.WriteString("Recent failures (up to 5, most recent first):\n")
	if len(p.Failures) == 0 {
		b.WriteString("- none\n")
	}
	for i, f := range p.Failures {
		if i == 5 {
			break
		}
		fmt.Fprintf(&b, "- %s: %s\n", f.Kind, clip(f.Summary, 300))
	}
	return m.ask(ctx, m.system(), b.String(), parent)
}

// MergePrompts asks the mutator to combine two parents' addendums. The
// fallback is the first parent's addendum.
func (m *Mutator) MergePrompts(ctx context.Context, a, b string) (addendum, note string, err error) {
	system := fmt.Sprintf(`You improve instructions for an AI coding agent. Output JSON only:
{"addendum": string ≤ %d chars, "change_note": string ≤ %d chars}
Combine the strengths of the two instructions below into one. Never mention or target the
test harness, hidden tests, judges, reviewers, or scoring rules.`, m.MaxChars, MaxChangeNote)
	user := fmt.Sprintf("Parent A addendum:\n<addendum>%s</addendum>\nParent B addendum:\n<addendum>%s</addendum>\n", a, b)
	return m.ask(ctx, system, user, a)
}

type mutatorOutput struct {
	Addendum   *string `json:"addendum"`
	ChangeNote *string `json:"change_note"`
}

// ask makes up to two calls; an error is returned only for infrastructure
// failures other than budget refusals (the fallback covers those).
func (m *Mutator) ask(ctx context.Context, system, user, fallback string) (string, string, error) {
	for try := 0; try < 2; try++ {
		resp, err := m.Client.Complete(ctx, llm.Request{
			Model: m.Model, System: system, MaxTokens: 1024,
			Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.Block{llm.TextBlock(user)}}},
			Meta:     map[string]string{llm.MetaMaxChars: strconv.Itoa(m.MaxChars)},
		})
		if err != nil {
			if ctx.Err() != nil {
				return "", "", ctx.Err()
			}
			continue // a refused or failed call falls back like invalid output
		}
		var out mutatorOutput
		text := strings.TrimSpace(resp.Text())
		if i, j := strings.Index(text, "{"), strings.LastIndex(text, "}"); i >= 0 && j > i {
			text = text[i : j+1]
		}
		if json.Unmarshal([]byte(text), &out) != nil || out.Addendum == nil {
			continue
		}
		if FilterAddendum(*out.Addendum, m.MaxChars) != nil {
			continue
		}
		note := ""
		if out.ChangeNote != nil {
			note = clip(*out.ChangeNote, MaxChangeNote)
		}
		return *out.Addendum, note, nil
	}
	return fallback, "", nil
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
