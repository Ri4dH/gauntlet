// Package judge decides what is true: static checks, the test gate, the merge
// queue, post-merge regression, flaky-test detection and bug attribution.
// Agents are paid only on its verdicts; it trusts nothing but judge-generated
// JUnit reports and its own git repository.
package judge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
)

// TicketInfo is what the judge needs to know about a ticket.
type TicketInfo struct {
	ID         string
	Title      string
	Difficulty int
	Deps       []string
}

// TicketLookup resolves tickets (for fix-ticket creation).
type TicketLookup interface {
	Ticket(id string) (TicketInfo, bool)
}

// Options configures a Judge.
type Options struct {
	Repo     *gitx.Repo
	Runner   Runner
	Recorder events.Recorder
	Tickets  TicketLookup
	// HiddenDir is the judge-owned copy of the hidden tests (the same
	// directory the Runner mounts at /judge/tests).
	HiddenDir  string
	ScratchDir string
	Static     StaticConfig
	// HiddenFeedback is counts, names or none.
	HiddenFeedback string
	// VisibleCommand must write /out/visible.xml.
	VisibleCommand string
	// HiddenCommand is a template with {report} and {paths}.
	HiddenCommand string
	BaseRate      int64
	// Branch is the integration branch (default "main").
	Branch string
	// Reference resolves the reference implementation used to verify bug
	// claims (Arena). Nil disables claim verification.
	Reference ReferenceSource
	// Suite is Workspace mode: there are no hidden tests. The gate runs
	// VisibleCommand only, and regression, flake reruns and bisect run the
	// whole suite (VisibleCommand) and read the tests they need from it.
	Suite bool
	// VisibleReport is the report file VisibleCommand writes in /out
	// (default visible.xml; Workspace: report.xml).
	VisibleReport string
}

// Attempt is the judge's view of a submitted attempt.
type Attempt struct {
	ID, TicketID, AgentID string
	Title, Summary        string
	Base, Head            string // commits in the judge repository
	Retry                 int
}

type mergedTicket struct {
	TicketID, Commit, AttemptID, AgentID string
}

// Judge is not safe for concurrent merges; the merge queue is a single
// goroutine. Gates may run concurrently.
type Judge struct {
	o      Options
	static *staticChecker

	mu          sync.Mutex
	gatedTree   map[string]string   // attempt -> tree of its last passing gate
	merged      []mergedTicket      // in merge order, this generation
	prevFailing map[string]bool     // tests failing in the previous regression run
	lastPass    map[string]string   // test -> last commit where it passed
	fixTests    map[string][]string // fix ticket -> test IDs it must make pass
	quarantine  map[string]bool     // flaky tests, for the whole season
	bugSeq      int
	scratchSeq  int
}

// New returns a Judge.
func New(o Options) (*Judge, error) {
	if o.Repo == nil || o.Runner == nil || o.Recorder == nil {
		return nil, errors.New("judge: repo, runner and recorder are required")
	}
	if o.VisibleReport == "" {
		o.VisibleReport = "visible.xml"
	}
	if !strings.Contains(o.VisibleCommand, "/out/"+o.VisibleReport) {
		return nil, fmt.Errorf("judge: the visible test command must write /out/%s", o.VisibleReport)
	}
	if !o.Suite && (!strings.Contains(o.HiddenCommand, "{report}") || !strings.Contains(o.HiddenCommand, "{paths}")) {
		return nil, errors.New("judge: the hidden test command needs {report} and {paths}")
	}
	if o.Branch == "" {
		o.Branch = "main"
	}
	if o.ScratchDir == "" {
		o.ScratchDir = os.TempDir()
	}
	if err := os.MkdirAll(o.ScratchDir, 0o755); err != nil {
		return nil, err
	}
	sc, err := newStaticChecker(o.Static)
	if err != nil {
		return nil, err
	}
	j := &Judge{o: o, static: sc, quarantine: map[string]bool{}}
	j.Reset()
	return j, nil
}

// Reset clears per-generation state (the quarantine and bug numbering are
// kept for the whole season).
func (j *Judge) Reset() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.gatedTree = map[string]string{}
	j.merged = nil
	j.prevFailing = map[string]bool{}
	j.lastPass = map[string]string{}
	j.fixTests = map[string][]string{}
}

func (j *Judge) record(ctx context.Context, p events.Payload) error {
	if err := j.o.Recorder.Record(ctx, events.ActorSystem, p); err != nil {
		return fmt.Errorf("judge: record %s: %w", p.EventType(), err)
	}
	return nil
}

// StaticCheck runs the host-side checks on base..head and records
// StaticCheckFailed when anything is wrong.
func (j *Judge) StaticCheck(ctx context.Context, a Attempt) ([]events.Violation, error) {
	vs, err := j.static.check(ctx, j.o.Repo, a.Base, a.Head)
	if err != nil {
		return nil, fmt.Errorf("judge: static check %s: %w", a.ID, err)
	}
	if len(vs) > 0 {
		if err := j.record(ctx, events.StaticCheckFailed{AttemptID: a.ID, Violations: vs}); err != nil {
			return nil, err
		}
	}
	return vs, nil
}

// exportTree exports a tree into a fresh scratch directory. The caller
// removes it.
func (j *Judge) exportTree(ctx context.Context, treeish string) (string, error) {
	j.mu.Lock()
	j.scratchSeq++
	dir := filepath.Join(j.o.ScratchDir, fmt.Sprintf("tree-%d", j.scratchSeq))
	j.mu.Unlock()
	os.RemoveAll(dir)
	if err := j.o.Repo.Export(ctx, treeish, dir); err != nil {
		return "", fmt.Errorf("judge: export %s: %w", treeish, err)
	}
	return dir, nil
}

// hiddenCmd renders the hidden test command for paths and a report name.
func (j *Judge) hiddenCmd(report string, paths []string) string {
	return RenderCommand(j.o.HiddenCommand, report, paths)
}

// RenderCommand fills a hidden-test command template: {report} becomes the
// report file name and {paths} the shell-quoted test paths.
func RenderCommand(template, report string, paths []string) string {
	quoted := make([]string, len(paths))
	for i, p := range paths {
		quoted[i] = shellQuote(p)
	}
	return strings.NewReplacer("{report}", report, "{paths}", strings.Join(quoted, " ")).Replace(template)
}

// ticketDirs returns the container paths of a ticket's hidden test sets that
// exist (sets: "acceptance", "edge").
func (j *Judge) ticketDirs(ticket string, sets ...string) []string {
	var out []string
	for _, s := range sets {
		if info, err := os.Stat(filepath.Join(j.o.HiddenDir, ticket, s)); err == nil && info.IsDir() {
			out = append(out, "/judge/tests/"+ticket+"/"+s)
		}
	}
	return out
}

// nodePath turns a test ID ("tests/T01/edge/test_x.py::test_y") into a
// pytest node ID under /judge.
func nodePath(testID string) string { return "/judge/" + testID }

// testTicket returns the ticket and set ("acceptance"/"edge") of a hidden
// test ID, or empty strings.
func testTicket(testID string) (ticket, set string) {
	file, _, _ := strings.Cut(testID, "::")
	parts := strings.Split(file, "/")
	if len(parts) >= 4 && parts[0] == "tests" {
		return parts[1], parts[2]
	}
	return "", ""
}

// testName returns the function name of a test ID.
func testName(testID string) string {
	if i := strings.LastIndex(testID, "::"); i >= 0 {
		return testID[i+2:]
	}
	return testID
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
