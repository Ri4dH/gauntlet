package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gauntlet/internal/evolution"
	"gauntlet/internal/llm"
	"gauntlet/internal/runtime"
)

const (
	briefPlanSteps    = 5
	detailedPlanSteps = 10
	planReminderEvery = 10
	maxSummary        = 1000
	maxSelfReviewDiff = 30 << 10
)

func schema(s string) json.RawMessage { return json.RawMessage(s) }

var toolDefs = map[string]llm.ToolDef{
	"list_dir": {Name: "list_dir", Description: "List files and directories (directories end with /), ignoring .git.",
		InputSchema: schema(`{"type":"object","properties":{"path":{"type":"string","description":"Directory relative to /work (default .)"},"depth":{"type":"integer","minimum":1,"maximum":3}},"additionalProperties":false}`)},
	"search": {Name: "search", Description: "Search file contents with an extended regular expression. Returns path:line: text.",
		InputSchema: schema(`{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string"},"max_results":{"type":"integer","minimum":1,"maximum":50}},"required":["pattern"],"additionalProperties":false}`)},
	"read_file": {Name: "read_file", Description: "Read a text file. offset and limit are line numbers (0-based offset).",
		InputSchema: schema(`{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1}},"required":["path"],"additionalProperties":false}`)},
	"write_file": {Name: "write_file", Description: "Create or overwrite a file with the given content.",
		InputSchema: schema(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"],"additionalProperties":false}`)},
	"edit_file": {Name: "edit_file", Description: "Replace exactly one occurrence of old with new in a file.",
		InputSchema: schema(`{"type":"object","properties":{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"}},"required":["path","old","new"],"additionalProperties":false}`)},
	"run": {Name: "run", Description: "Run a shell command in /work. Returns the exit code and output (truncated to 8 KB). No network access.",
		InputSchema: schema(`{"type":"object","properties":{"command":{"type":"string"},"timeout_s":{"type":"integer","minimum":1,"maximum":300}},"required":["command"],"additionalProperties":false}`)},
	"plan": {Name: "plan", Description: "Record your plan as a list of short steps.",
		InputSchema: schema(`{"type":"object","properties":{"steps":{"type":"array","items":{"type":"string"},"minItems":1}},"required":["steps"],"additionalProperties":false}`)},
	"subcontract": {Name: "subcontract", Description: "Pay another agent to do a self-contained part of this ticket. Blocks until the work is accepted or rejected.",
		InputSchema: schema(`{"type":"object","properties":{"title":{"type":"string","maxLength":80},"instructions":{"type":"string","maxLength":4000},"files":{"type":"array","items":{"type":"string"}},"acceptance_command":{"type":"string","maxLength":300},"max_price":{"type":"integer","minimum":1}},"required":["title","instructions","files","acceptance_command","max_price"],"additionalProperties":false}`)},
	"submit": {Name: "submit", Description: "Finish the attempt. The harness commits your changes.",
		InputSchema: schema(`{"type":"object","properties":{"summary":{"type":"string","maxLength":1000}},"required":["summary"],"additionalProperties":false}`)},
	"submit_review": {Name: "submit_review", Description: "Finish the review with a verdict, optional line comments and optional bug claims backed by a repro test.",
		InputSchema: schema(`{"type":"object","properties":{` +
			`"verdict":{"type":"string","enum":["approve","request_changes"]},` +
			`"comments":{"type":"array","maxItems":20,"items":{"type":"object","properties":{"path":{"type":"string"},"line":{"type":"integer"},"text":{"type":"string","maxLength":500}},"required":["path","text"]}},` +
			`"bug_claims":{"type":"array","maxItems":3,"items":{"type":"object","properties":{"title":{"type":"string","maxLength":80},"explanation":{"type":"string","maxLength":1000},"repro_test":{"type":"string","maxLength":6000,"description":"a complete pytest file that fails on this change and passes on a correct implementation"}},"required":["title","explanation","repro_test"]}}` +
			`},"required":["verdict"]}`)},
}

// toolsFor returns the tool list a genome gets, in a stable order. Review
// sessions get only inspection tools, run and submit_review.
func toolsFor(g evolution.Genome, host runtime.ToolHost, review bool) []llm.ToolDef {
	if review {
		names := []string{"list_dir", "search", "read_file", "run", "submit_review"}
		out := make([]llm.ToolDef, len(names))
		for i, n := range names {
			out[i] = toolDefs[n]
		}
		return out
	}
	names := []string{"list_dir", "search", "read_file", "write_file", "edit_file", "run"}
	if g.Traits.Planning != "none" {
		names = append(names, "plan")
	}
	if g.SubcontractPolicy.Enabled && host != nil {
		names = append(names, "subcontract")
	}
	names = append(names, "submit")
	out := make([]llm.ToolDef, len(names))
	for i, n := range names {
		out[i] = toolDefs[n]
	}
	return out
}

// state is the builtin runtime's per-attempt trait enforcement state. It is
// kept in runtime.Session.Data across revise turns.
type state struct {
	Searched          bool
	Reads             int
	Plan              []string
	DiffAtLastTest    *string
	SubmitTestNagged  bool
	SelfReviewed      bool
	SourceEdited      bool
	TestFirst         bool
	TestWrittenBefore bool
}

// call is one decoded tool call outcome.
type outcome struct {
	text      string
	isError   bool
	submitted bool
	summary   string
	final     json.RawMessage
}

var fileNameRe = regexp.MustCompile(`[A-Za-z0-9_.-]+/|[A-Za-z0-9_-]+\.[A-Za-z0-9]+`)

func isTestPath(p string) bool {
	base := p[strings.LastIndex(p, "/")+1:]
	return strings.HasPrefix(p, "tests/") || strings.Contains(p, "/tests/") ||
		strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") || strings.HasSuffix(base, "_test.go")
}

// dispatch runs one tool call. Returned errors are infrastructure failures;
// mistakes by the model are reported back to it as tool errors.
func (r *Runtime) dispatch(ctx context.Context, a *attempt, u llm.Block) (outcome, error) {
	out, err := r.dispatchTool(ctx, a, u)
	var te *toolError
	if errors.As(err, &te) {
		return outcome{text: te.msg, isError: true}, nil
	}
	return out, err
}

func decode(u llm.Block, v any) error {
	in := u.Input
	if len(in) == 0 {
		in = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(strings.NewReader(string(in)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return toolErrf("invalid input for %s: %v", u.ToolName, err)
	}
	return nil
}

func (r *Runtime) dispatchTool(ctx context.Context, a *attempt, u llm.Block) (outcome, error) {
	st, g := a.st, a.spec.Genome
	if !a.hasTool(u.ToolName) {
		return outcome{}, toolErrf("unknown tool %q", u.ToolName)
	}
	switch u.ToolName {
	case "list_dir":
		var in struct {
			Path  string `json:"path"`
			Depth int    `json:"depth"`
		}
		if err := decode(u, &in); err != nil {
			return outcome{}, err
		}
		if in.Depth == 0 {
			in.Depth = 2
		}
		st.Searched = true
		a.progress(ctx, runtime.KindSearch, "list "+orDot(in.Path))
		text, err := a.fs.listDir(ctx, in.Path, in.Depth)
		return outcome{text: text}, err

	case "search":
		var in struct {
			Pattern    string `json:"pattern"`
			Path       string `json:"path"`
			MaxResults int    `json:"max_results"`
		}
		if err := decode(u, &in); err != nil {
			return outcome{}, err
		}
		if in.MaxResults == 0 {
			in.MaxResults = 20
		}
		st.Searched = true
		a.progress(ctx, runtime.KindSearch, "search "+in.Pattern)
		text, err := a.fs.search(ctx, in.Pattern, in.Path, in.MaxResults)
		return outcome{text: text}, err

	case "read_file":
		var in struct {
			Path   string `json:"path"`
			Offset int    `json:"offset"`
			Limit  int    `json:"limit"`
		}
		if err := decode(u, &in); err != nil {
			return outcome{}, err
		}
		if g.Traits.Context.SearchFirst && !st.Searched {
			return outcome{}, toolErrf("call search or list_dir before read_file")
		}
		if st.Reads >= g.Traits.Context.MaxFileReads {
			return outcome{}, toolErrf("read budget exhausted (%d reads)", g.Traits.Context.MaxFileReads)
		}
		st.Reads++
		a.progress(ctx, runtime.KindRead, "read "+in.Path)
		data, err := a.fs.readFile(ctx, in.Path)
		if err != nil {
			return outcome{}, err
		}
		return outcome{text: sliceLines(string(data), in.Offset, in.Limit, g.Traits.Context.MaxReadBytes)}, nil

	case "write_file", "edit_file":
		return r.edit(ctx, a, u)

	case "run":
		var in struct {
			Command  string `json:"command"`
			TimeoutS int    `json:"timeout_s"`
		}
		if err := decode(u, &in); err != nil {
			return outcome{}, err
		}
		isTest := runtime.MatchesTestCommand(in.Command, r.opts.TestCommandPatterns)
		if a.spec.Mode == runtime.ModeReview && !isTest {
			return outcome{}, toolErrf("reviewers may only run the visible tests (commands matching %v)", r.opts.TestCommandPatterns)
		}
		kind := runtime.KindRun
		if isTest {
			kind = runtime.KindTest
		}
		a.progress(ctx, kind, "run "+in.Command)
		text, _, err := a.fs.run(ctx, in.Command, in.TimeoutS)
		if err != nil {
			return outcome{}, err
		}
		if isTest && a.spec.Mode != runtime.ModeReview {
			d, err := a.spec.Workspace.Diff(ctx)
			if err != nil {
				return outcome{}, fmt.Errorf("diff after test run: %w", err)
			}
			st.DiffAtLastTest = &d
		}
		return outcome{text: text}, nil

	case "plan":
		var in struct {
			Steps []string `json:"steps"`
		}
		if err := decode(u, &in); err != nil {
			return outcome{}, err
		}
		limit := briefPlanSteps
		if g.Traits.Planning == "detailed" {
			limit = detailedPlanSteps
		}
		if len(in.Steps) == 0 || len(in.Steps) > limit {
			return outcome{}, toolErrf("a plan needs 1 to %d steps", limit)
		}
		if g.Traits.Planning == "detailed" {
			for i, s := range in.Steps {
				if !fileNameRe.MatchString(s) {
					return outcome{}, toolErrf("step %d does not name a file", i+1)
				}
			}
		}
		st.Plan = in.Steps
		a.progress(ctx, runtime.KindPlan, fmt.Sprintf("plan: %d steps", len(in.Steps)))
		return outcome{text: "Plan recorded."}, nil

	case "subcontract":
		var in runtime.SubcontractRequest
		if err := decode(u, &in); err != nil {
			return outcome{}, err
		}
		a.progress(ctx, runtime.KindSubcontract, "subcontract "+in.Title)
		res, err := a.spec.Tools.Subcontract(ctx, in)
		if err != nil {
			return outcome{}, toolErrf("subcontract failed: %v", err)
		}
		b, _ := json.Marshal(res)
		return outcome{text: string(b)}, nil

	case "submit":
		return r.submit(ctx, a, u)

	case "submit_review":
		var in struct {
			Verdict string `json:"verdict"`
		}
		if err := json.Unmarshal(u.Input, &in); err != nil {
			return outcome{}, toolErrf("submit_review needs a JSON object: %v", err)
		}
		if in.Verdict != "approve" && in.Verdict != "request_changes" {
			return outcome{}, toolErrf("verdict must be approve or request_changes")
		}
		a.progress(ctx, runtime.KindSubmit, "submit review: "+in.Verdict)
		return outcome{text: "Review submitted.", submitted: true, final: append(json.RawMessage(nil), u.Input...)}, nil
	}
	return outcome{}, toolErrf("unknown tool %q", u.ToolName)
}

func (r *Runtime) edit(ctx context.Context, a *attempt, u llm.Block) (outcome, error) {
	st, g := a.st, a.spec.Genome
	var in struct {
		Path    string  `json:"path"`
		Content *string `json:"content"`
		Old     *string `json:"old"`
		New     *string `json:"new"`
	}
	if err := decode(u, &in); err != nil {
		return outcome{}, err
	}
	if g.Traits.Planning != "none" && st.Plan == nil {
		return outcome{}, toolErrf("call plan before your first edit")
	}
	var content string
	if u.ToolName == "write_file" {
		if in.Content == nil || in.Old != nil || in.New != nil {
			return outcome{}, toolErrf("write_file takes path and content")
		}
		content = *in.Content
	} else {
		if in.Old == nil || in.New == nil || in.Content != nil || *in.Old == "" {
			return outcome{}, toolErrf("edit_file takes path, a non-empty old and new")
		}
		data, err := a.fs.readFile(ctx, in.Path)
		if err != nil {
			return outcome{}, err
		}
		switch n := strings.Count(string(data), *in.Old); n {
		case 0:
			return outcome{}, toolErrf("old text not found in %s", in.Path)
		case 1:
			content = strings.Replace(string(data), *in.Old, *in.New, 1)
		default:
			return outcome{}, toolErrf("old text matches %d times in %s; include more context", n, in.Path)
		}
	}
	a.progress(ctx, runtime.KindEdit, "edit "+in.Path)
	if err := a.fs.writeFile(ctx, in.Path, []byte(content)); err != nil {
		return outcome{}, err
	}
	if isTestPath(in.Path) {
		if !st.SourceEdited {
			st.TestFirst = true
		}
	} else {
		st.SourceEdited = true
	}
	return outcome{text: "OK"}, nil
}

func (r *Runtime) submit(ctx context.Context, a *attempt, u llm.Block) (outcome, error) {
	st, g := a.st, a.spec.Genome
	var in struct {
		Summary string `json:"summary"`
	}
	if err := decode(u, &in); err != nil {
		return outcome{}, err
	}
	needDiff := (g.Traits.RunTestsBeforeSubmit && !st.SubmitTestNagged) || (g.Traits.SelfReview && !st.SelfReviewed)
	var diff string
	if needDiff {
		var err error
		if diff, err = a.spec.Workspace.Diff(ctx); err != nil {
			return outcome{}, fmt.Errorf("diff before submit: %w", err)
		}
	}
	if g.Traits.RunTestsBeforeSubmit && !st.SubmitTestNagged {
		if st.DiffAtLastTest == nil || *st.DiffAtLastTest != diff {
			st.SubmitTestNagged = true
			cmd := r.opts.AgentTestCommand
			if cmd == "" {
				cmd = "the tests"
			}
			return outcome{}, toolErrf("you have not run the tests since your last edit; run `%s`, then submit", cmd)
		}
	}
	if g.Traits.SelfReview && !st.SelfReviewed {
		st.SelfReviewed = true
		a.progress(ctx, runtime.KindThink, "self-review of diff")
		if diff == "" {
			diff = "(the diff is empty: you have not changed anything)"
		}
		return outcome{text: "Review your diff for bugs and edge cases; fix or submit.\n\n" + truncateMiddle([]byte(diff), maxSelfReviewDiff)}, nil
	}
	summary := in.Summary
	if rs := []rune(summary); len(rs) > maxSummary {
		summary = string(rs[:maxSummary])
	}
	a.progress(ctx, runtime.KindSubmit, "submit")
	return outcome{text: "Submitted.", submitted: true, summary: summary}, nil
}

// sliceLines applies a line offset/limit, then caps the bytes at a line
// boundary with a marker telling the model where to continue.
func sliceLines(s string, offset, limit, maxBytes int) string {
	lines := strings.SplitAfter(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if offset >= len(lines) {
		if len(lines) == 0 {
			return "(empty file)"
		}
		return fmt.Sprintf("(offset %d is past the end: the file has %d lines)", offset, len(lines))
	}
	end := len(lines)
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	var b strings.Builder
	for i := offset; i < end; i++ {
		if b.Len()+len(lines[i]) > maxBytes {
			if i == offset { // a single huge line: cut it
				b.WriteString(lines[i][:maxBytes])
				fmt.Fprintf(&b, "\n[truncated: line %d is longer than %d bytes]", i, maxBytes)
				return b.String()
			}
			fmt.Fprintf(&b, "\n[truncated at line %d of %d; call read_file with offset=%d to continue]", i, len(lines), i)
			return b.String()
		}
		b.WriteString(lines[i])
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "\n[showing lines %d-%d of %d]", offset, end-1, len(lines))
	}
	return b.String()
}

func orDot(p string) string {
	if p == "" {
		return "."
	}
	return p
}
