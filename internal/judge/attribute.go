package judge

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"gauntlet/internal/events"
)

// Attribution methods.
const (
	MethodDirect     = "direct"
	MethodBisect     = "bisect"
	MethodUserReport = "user_report"
)

// FixTicket is the ticket created for an escaped bug.
type FixTicket struct {
	ID          string
	Title       string
	Description string
	Difficulty  int
	Deps        []string
	Bounty      int64
}

// EscapedBug is a group of consistently failing tests attributed to one merge.
type EscapedBug struct {
	ID        string
	Tests     []string
	Good, Bad string // the culprit's parent and the culprit merge commit
	AttemptID string
	AgentID   string
	TicketID  string // the ticket the culprit merge implemented
	Method    string
	Fix       FixTicket
}

type culprit struct {
	commit string
	direct bool
}

// Attribute finds the merge that introduced each consistent failure (direct
// for the just-merged ticket's own edge tests, otherwise by bisecting the
// first-parent history), groups tests by culprit into escaped bugs, and
// records EscapedBugDetected, BugAttributed and a fix TicketCreated for each.
// Clawbacks are settled by the market.
func (j *Judge) Attribute(ctx context.Context, r RegressionResult) ([]EscapedBug, error) {
	if len(r.Consistent) == 0 {
		return nil, nil
	}
	j.mu.Lock()
	var latest mergedTicket
	if n := len(j.merged); n > 0 {
		latest = j.merged[n-1]
	}
	j.mu.Unlock()

	byCommit := map[string][]string{}
	allDirect := map[string]bool{}
	for _, t := range r.Consistent {
		c, err := j.findCulprit(ctx, t, r.Commit, latest)
		if err != nil {
			return nil, err
		}
		if _, seen := byCommit[c.commit]; !seen {
			allDirect[c.commit] = true
		}
		byCommit[c.commit] = append(byCommit[c.commit], t)
		allDirect[c.commit] = allDirect[c.commit] && c.direct
	}
	commits := make([]string, 0, len(byCommit))
	for c := range byCommit {
		commits = append(commits, c)
	}
	order, err := j.historyOrder(ctx, r.Commit)
	if err != nil {
		return nil, err
	}
	sort.Slice(commits, func(a, b int) bool { return order[commits[a]] < order[commits[b]] })

	var bugs []EscapedBug
	for _, c := range commits {
		bug, err := j.recordBug(ctx, c, byCommit[c], allDirect[c])
		if err != nil {
			return nil, err
		}
		bugs = append(bugs, bug)
	}
	return bugs, nil
}

func (j *Judge) findCulprit(ctx context.Context, test, bad string, latest mergedTicket) (culprit, error) {
	ticket, set := testTicket(test)
	if set == "edge" && ticket == latest.TicketID && latest.Commit == bad {
		return culprit{commit: bad, direct: true}, nil
	}
	j.mu.Lock()
	good := j.lastPass[test]
	if good == "" {
		for _, m := range j.merged {
			if m.TicketID == ticket {
				good = m.Commit
			}
		}
	}
	j.mu.Unlock()
	if good == "" {
		return culprit{commit: bad}, nil // inconclusive: blame the most recent merge
	}
	commits, err := j.o.Repo.FirstParentRange(ctx, good, bad)
	if err != nil {
		return culprit{}, err
	}
	if len(commits) <= 1 {
		return culprit{commit: bad}, nil
	}
	// Invariant: the test passes at index lo (lo = -1 is good) and fails at hi.
	lo, hi := -1, len(commits)-1
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		fails, ok, err := j.failsAt(ctx, commits[mid], test)
		if err != nil {
			return culprit{}, err
		}
		if !ok {
			return culprit{commit: bad}, nil // inconclusive
		}
		if fails {
			hi = mid
		} else {
			lo = mid
		}
	}
	return culprit{commit: commits[hi]}, nil
}

// historyOrder maps each first-parent commit up to head to its position.
func (j *Judge) historyOrder(ctx context.Context, head string) (map[string]int, error) {
	out, err := j.o.Repo.Git(ctx, "rev-list", "--reverse", "--first-parent", head)
	if err != nil {
		return nil, err
	}
	order := map[string]int{}
	for i, c := range strings.Fields(out) {
		order[c] = i
	}
	return order, nil
}

func (j *Judge) recordBug(ctx context.Context, commit string, tests []string, direct bool) (EscapedBug, error) {
	sort.Strings(tests)
	trailers, err := j.o.Repo.Trailers(ctx, commit)
	if err != nil {
		return EscapedBug{}, err
	}
	parent, err := j.o.Repo.RevParse(ctx, commit+"^")
	if err != nil {
		return EscapedBug{}, err
	}
	j.mu.Lock()
	j.bugSeq++
	bugID := fmt.Sprintf("BUG-%03d", j.bugSeq)
	j.mu.Unlock()
	bug := EscapedBug{ID: bugID, Tests: tests, Good: parent, Bad: commit, Method: MethodBisect,
		AttemptID: trailers["Gauntlet-Attempt"], AgentID: trailers["Gauntlet-Agent"], TicketID: trailers["Gauntlet-Ticket"]}
	if direct {
		bug.Method = MethodDirect
	}
	if bug.AttemptID == "" {
		return EscapedBug{}, fmt.Errorf("judge: commit %s has no Gauntlet-Attempt trailer", commit)
	}
	bug.Fix = j.fixTicket(bug)

	recs := []events.Payload{
		events.EscapedBugDetected{BugID: bugID, Tests: tests, GoodCommit: parent, BadCommit: commit},
		events.BugAttributed{BugID: bugID, AttemptID: bug.AttemptID, AgentID: bug.AgentID, Commit: commit, Method: bug.Method},
		events.TicketCreated{TicketID: bug.Fix.ID, Kind: "fix", Title: bug.Fix.Title, Difficulty: bug.Fix.Difficulty,
			Bounty: bug.Fix.Bounty, Deps: bug.Fix.Deps, SourceBugID: bugID, Description: bug.Fix.Description},
	}
	for _, p := range recs {
		if err := j.record(ctx, p); err != nil {
			return EscapedBug{}, err
		}
	}
	j.mu.Lock()
	j.fixTests[bug.Fix.ID] = tests
	j.mu.Unlock()
	return bug, nil
}

// fixTicket builds the fix ticket. Only test function names are revealed:
// never the hidden test source or failure output.
func (j *Judge) fixTicket(b EscapedBug) FixTicket {
	names := make([]string, len(b.Tests))
	for i, t := range b.Tests {
		names[i] = testName(t)
	}
	title := "Fix regression: " + strings.Join(names, ", ")
	if r := []rune(title); len(r) > 80 {
		title = string(r[:79]) + "…"
	}
	difficulty, deps := 1, []string{}
	if t, ok := j.lookup(b.TicketID); ok {
		difficulty = max(1, t.Difficulty-1)
		deps = append(deps, t.Deps...)
	}
	desc := fmt.Sprintf("An escaped bug was found after %s was merged. These hidden tests now fail on main and must pass again:\n- %s\n",
		b.TicketID, strings.Join(names, "\n- "))
	if j.o.Suite { // Workspace: the tests are the user's own, visible to agents
		desc = fmt.Sprintf("An escaped bug was found after %s was merged. These tests now fail on the integration branch and must pass again:\n- %s\n",
			b.TicketID, strings.Join(b.Tests, "\n- "))
	}
	return FixTicket{ID: "FIX-" + strings.TrimPrefix(b.ID, "BUG-"), Title: title, Description: desc,
		Difficulty: difficulty, Deps: deps, Bounty: int64(difficulty) * j.o.BaseRate}
}

func (j *Judge) lookup(id string) (TicketInfo, bool) {
	if j.o.Tickets == nil {
		return TicketInfo{}, false
	}
	return j.o.Tickets.Ticket(id)
}

// UserBug records a bug the user reported on a merged ticket (Workspace):
// BugAttributed{user_report} to the attempt whose merge commit is commit,
// and a fix ticket whose description is the user's report.
func (j *Judge) UserBug(ctx context.Context, commit, text string) (EscapedBug, error) {
	trailers, err := j.o.Repo.Trailers(ctx, commit)
	if err != nil {
		return EscapedBug{}, err
	}
	parent, err := j.o.Repo.RevParse(ctx, commit+"^")
	if err != nil {
		return EscapedBug{}, err
	}
	bug := EscapedBug{Tests: []string{}, Good: parent, Bad: commit, Method: MethodUserReport,
		AttemptID: trailers["Gauntlet-Attempt"], AgentID: trailers["Gauntlet-Agent"], TicketID: trailers["Gauntlet-Ticket"]}
	if bug.AttemptID == "" {
		return EscapedBug{}, fmt.Errorf("judge: commit %s has no Gauntlet-Attempt trailer", commit)
	}
	j.mu.Lock()
	j.bugSeq++
	bug.ID = fmt.Sprintf("BUG-%03d", j.bugSeq)
	j.mu.Unlock()
	difficulty, deps := 1, []string{}
	title := "Fix reported bug in " + bug.TicketID
	if t, ok := j.lookup(bug.TicketID); ok {
		difficulty = max(1, t.Difficulty-1)
		deps = append(deps, t.Deps...)
		title = "Fix reported bug: " + t.Title
	}
	if r := []rune(title); len(r) > 80 {
		title = string(r[:79]) + "…"
	}
	bug.Fix = FixTicket{ID: "FIX-" + strings.TrimPrefix(bug.ID, "BUG-"), Title: title, Difficulty: difficulty, Deps: deps,
		Bounty:      int64(difficulty) * j.o.BaseRate,
		Description: fmt.Sprintf("The user reported a bug in %s (%s):\n\n%s\n", bug.TicketID, title, strings.TrimSpace(text))}
	recs := []events.Payload{
		events.BugAttributed{BugID: bug.ID, AttemptID: bug.AttemptID, AgentID: bug.AgentID, Commit: commit, Method: bug.Method},
		events.TicketCreated{TicketID: bug.Fix.ID, Kind: "fix", Title: bug.Fix.Title, Difficulty: bug.Fix.Difficulty,
			Bounty: bug.Fix.Bounty, Deps: bug.Fix.Deps, SourceBugID: bug.ID, ParentAttemptID: bug.AttemptID, Description: bug.Fix.Description},
	}
	for _, p := range recs {
		if err := j.record(ctx, p); err != nil {
			return EscapedBug{}, err
		}
	}
	return bug, nil
}
