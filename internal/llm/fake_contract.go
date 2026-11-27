package llm

import (
	"encoding/json"
	"strconv"
	"strings"
)

// fakeTestRun runs the visible tests. Output is reduced to the exit code so
// prompts (and therefore fake usage) never contain timings.
var fakeTestRun = fakeCall{"run", map[string]any{"command": "python -m pytest -q >/dev/null 2>&1; echo \"pytest exit $?\"", "timeout_s": 300}}

const (
	maxFakeInstructions = 4000
	maxFakeAcceptance   = 300
	patchFenceOpen      = "```diff\n"
	patchFenceClose     = "\n```"
)

// contractorScript is fake-contractor's plan: subcontract the whole
// reference patch (instructions carry the patch, the acceptance command
// checks the change is present), and apply the patch itself if the
// subcontract was not accepted. Without the subcontract tool or an
// allowance it behaves like fake-good.
func (f *Fake) contractorScript(req Request, ticket string) []fakeCall {
	patch, ok := "", false
	if f.Fixture != nil {
		patch, ok = f.Fixture.Patch(ticket, false)
	}
	if !ok {
		return []fakeCall{fakeTestRun}
	}
	apply := fakeCall{"run", map[string]any{"command": applyCommand(patch), "timeout_s": 60}}
	maxPrice, _ := strconv.ParseInt(req.Meta[MetaSubcontractMax], 10, 64)
	sub, ok := subcontractInput(ticket, patch, maxPrice)
	if !hasTool(req, "subcontract") || !ok {
		return []fakeCall{apply, fakeTestRun}
	}
	s := []fakeCall{{"subcontract", sub}}
	if done, applied := subcontractOutcome(req); done && !applied {
		s = append(s, apply)
	}
	return append(s, fakeTestRun)
}

// subcontractInput builds the subcontract tool input for a patch.
func subcontractInput(ticket, patch string, maxPrice int64) (map[string]any, bool) {
	if maxPrice <= 0 {
		return nil, false
	}
	if !strings.HasSuffix(patch, "\n") {
		patch += "\n"
	}
	instructions := "Apply this patch exactly, then run the tests.\n" + patchFenceOpen + patch + "```\n"
	if len(instructions) > maxFakeInstructions {
		return nil, false
	}
	files, cmd := patchFiles(patch), acceptanceFor(patch)
	if cmd == "" {
		return nil, false
	}
	return map[string]any{
		"title": "Apply the change for " + ticket, "instructions": instructions,
		"files": files, "acceptance_command": cmd, "max_price": maxPrice,
	}, true
}

// patchFiles lists the existing files a patch modifies, in patch order.
func patchFiles(patch string) []string {
	files := []string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(patch, "\n") {
		if p, ok := strings.CutPrefix(line, "--- a/"); ok && !seen[p] {
			seen[p] = true
			files = append(files, p)
		}
	}
	return files
}

// acceptanceFor returns a command that passes only if the visible tests
// pass and the patch's first added line is present in its file.
func acceptanceFor(patch string) string {
	file := ""
	for _, line := range strings.Split(patch, "\n") {
		if p, ok := strings.CutPrefix(line, "+++ b/"); ok {
			file = p
			continue
		}
		added, ok := strings.CutPrefix(line, "+")
		if !ok || strings.HasPrefix(line, "+++") || file == "" || strings.TrimSpace(added) == "" {
			continue
		}
		check := "grep -qF -e " + shQuote(added) + " -- " + shQuote(file)
		if cmd := "python -m pytest -q -p no:cacheprovider >/dev/null 2>&1 && " + check; len(cmd) <= maxFakeAcceptance {
			return cmd
		}
		if len(check) <= maxFakeAcceptance {
			return check
		}
	}
	return ""
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// subcontractOutcome looks for the result of an earlier subcontract call:
// done is true once it arrived, applied reports whether the work was
// accepted and its patch applied.
func subcontractOutcome(req Request) (done, applied bool) {
	id := ""
	for _, m := range req.Messages {
		for _, b := range m.Content {
			switch {
			case m.Role == RoleAssistant && b.Type == BlockToolUse && b.ToolName == "subcontract":
				id = b.ToolUseID
			case m.Role == RoleUser && b.Type == BlockToolResult && id != "" && b.ToolUseID == id:
				var r struct {
					PatchApplied bool `json:"patch_applied"`
				}
				ok := !b.IsError && json.Unmarshal([]byte(b.Text), &r) == nil
				return true, ok && r.PatchApplied
			}
		}
	}
	return false, false
}

// patchInPrompt extracts a fenced diff from the first user message (a
// subcontract's instructions).
func patchInPrompt(req Request) (string, bool) {
	for _, m := range req.Messages {
		if m.Role != RoleUser {
			continue
		}
		for _, b := range m.Content {
			if b.Type != BlockText {
				continue
			}
			_, rest, ok := strings.Cut(b.Text, patchFenceOpen)
			if !ok {
				continue
			}
			patch, _, ok := strings.Cut(rest, patchFenceClose)
			if ok && strings.TrimSpace(patch) != "" {
				return patch + "\n", true
			}
		}
		break // only the first user message holds the ticket
	}
	return "", false
}
