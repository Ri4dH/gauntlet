package judge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// BugClaim is a reviewer's claim, backed by a pytest repro file.
type BugClaim struct {
	ID          string
	ReviewerID  string
	Title       string
	Explanation string
	ReproTest   string
}

// MaxReproBytes caps the size of a repro test.
const MaxReproBytes = 6000

var claimIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$`)

// forbiddenInRepro are signs that a repro test reads files it must not
// (hidden tests, other claims, the judge config). The claim containers do
// not even mount the hidden tests; this scan is defense in depth.
var forbiddenInRepro = []*regexp.Regexp{
	regexp.MustCompile(`/judge`),
	regexp.MustCompile(`__file__`),
	regexp.MustCompile(`\.\.[/\\]|['"]\.\.['"]`),
	regexp.MustCompile(`\b(os\.walk|os\.listdir|os\.scandir|glob\.|iglob|rglob)\b`),
	regexp.MustCompile(`\b(subprocess|os\.system|os\.popen)\b`),
}

// VerifyClaim decides an Arena bug claim. It is verified only if the repro
// collects at least one test, fails on the attempt's rebased tree, passes on
// the reference implementation at the ticket's state, and passes the static
// scan. A verified repro test is added to the ticket's acceptance set, so
// later attempts in this generation are gated on it. It returns the verdict
// and a short reason; events and settlement are the caller's job.
func (j *Judge) VerifyClaim(ctx context.Context, a Attempt, c BugClaim) (bool, string, error) {
	if j.o.Reference == nil {
		return false, "", fmt.Errorf("judge: no reference implementation configured")
	}
	if !claimIDRe.MatchString(c.ID) {
		return false, "", fmt.Errorf("judge: invalid claim id %q", c.ID)
	}
	if strings.TrimSpace(c.ReproTest) == "" {
		return false, "the claim has no repro test", nil
	}
	if len(c.ReproTest) > MaxReproBytes {
		return false, fmt.Sprintf("the repro test is longer than %d bytes", MaxReproBytes), nil
	}
	for _, re := range forbiddenInRepro {
		if re.MatchString(c.ReproTest) {
			return false, fmt.Sprintf("the repro test may not use %q", re.FindString(c.ReproTest)), nil
		}
	}

	dir := filepath.Join(j.o.ScratchDir, "claims", c.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, "", err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "test_claim.py"), []byte(c.ReproTest), 0o644); err != nil {
		return false, "", err
	}

	tree, conflicts, err := j.RebasedTree(ctx, a)
	if err != nil {
		return false, "", err
	}
	if len(conflicts) > 0 {
		return false, "the attempt no longer applies to main", nil
	}
	onAttempt, err := j.runClaim(ctx, tree, dir, c.ID)
	if err != nil {
		return false, "", err
	}
	if onAttempt == nil || len(onAttempt.Cases) == 0 {
		return false, "the repro test collected no tests", nil
	}
	if _, failed := onAttempt.Counts(false); failed == 0 {
		return false, "the repro test passes on the attempt", nil
	}
	ref, err := j.o.Reference.ReferenceCommit(ctx, a.TicketID)
	if err != nil {
		return false, "", err
	}
	onRef, err := j.runClaim(ctx, ref, dir, c.ID)
	if err != nil {
		return false, "", err
	}
	if onRef == nil || len(onRef.Cases) == 0 {
		return false, "the repro test does not run on the reference implementation", nil
	}
	if _, failed := onRef.Counts(true); failed > 0 {
		return false, "the repro test also fails on the reference implementation", nil
	}
	if err := j.addToAcceptance(a.TicketID, c); err != nil {
		return false, "", err
	}
	return true, "fails on the attempt and passes on the reference implementation", nil
}

// runClaim runs a claim's repro test against a tree, without hidden tests.
func (j *Judge) runClaim(ctx context.Context, treeish, claimDir, claimID string) (*Report, error) {
	dir, err := j.exportTree(ctx, treeish)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := "/judge/claims/" + claimID + "/test_claim.py"
	outs, err := j.o.Runner.Run(ctx, RunSpec{Tree: dir, NoHidden: true, ClaimDir: claimDir, ClaimID: claimID,
		Execs: []Exec{{Cmd: j.hiddenCmd("claim.xml", []string{path}), Report: "claim.xml"}}})
	if err != nil {
		return nil, err
	}
	if len(outs) != 1 {
		return nil, fmt.Errorf("judge: runner returned %d results for 1 command", len(outs))
	}
	rep, err := ParseJUnit(outs[0].Report)
	if err != nil {
		return nil, nil
	}
	return &rep, nil
}

// addToAcceptance copies a verified repro test into the judge-owned hidden
// tests of the ticket.
func (j *Judge) addToAcceptance(ticketID string, c BugClaim) error {
	dir := filepath.Join(j.o.HiddenDir, ticketID, "acceptance")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := "test_claim_" + strings.NewReplacer(".", "_", "-", "_").Replace(c.ID) + ".py"
	return os.WriteFile(filepath.Join(dir, name), []byte(c.ReproTest), 0o644)
}

var outReportRe = regexp.MustCompile(`/out/([A-Za-z0-9_.-]+\.xml)`)

// ReproducesInSuite is the test step of a Workspace claim (docs/workspace.md,
// "Bug claims in Workspace mode"): the repro test is copied into a writable
// copy of the attempt's rebased tree as test_gauntlet_claim.py and run with
// the project's runner (cmdTemplate with {file}, writing a JUnit report to
// /out/<name>.xml), after install when set. It reproduces if it collects at
// least one test and one fails.
func (j *Judge) ReproducesInSuite(ctx context.Context, a Attempt, c BugClaim, install, cmdTemplate string) (bool, string, error) {
	if !claimIDRe.MatchString(c.ID) {
		return false, "", fmt.Errorf("judge: invalid claim id %q", c.ID)
	}
	if strings.TrimSpace(c.ReproTest) == "" || len(c.ReproTest) > MaxReproBytes {
		return false, "the repro test is empty or too long", nil
	}
	for _, re := range forbiddenInRepro {
		if re.MatchString(c.ReproTest) {
			return false, fmt.Sprintf("the repro test may not use %q", re.FindString(c.ReproTest)), nil
		}
	}
	m := outReportRe.FindStringSubmatch(cmdTemplate)
	if m == nil {
		return false, "", fmt.Errorf("judge: the claim command must write a report to /out/<name>.xml")
	}
	tree, conflicts, err := j.RebasedTree(ctx, a)
	if err != nil {
		return false, "", err
	}
	if len(conflicts) > 0 {
		return false, "the attempt no longer applies to the integration branch", nil
	}
	claimDir := filepath.Join(j.o.ScratchDir, "claims", c.ID)
	if err := os.MkdirAll(claimDir, 0o755); err != nil {
		return false, "", err
	}
	defer os.RemoveAll(claimDir)
	if err := os.WriteFile(filepath.Join(claimDir, "test_claim.py"), []byte(c.ReproTest), 0o644); err != nil {
		return false, "", err
	}
	dir, err := j.exportTree(ctx, tree)
	if err != nil {
		return false, "", err
	}
	defer os.RemoveAll(dir)
	script := "rm -rf /tmp/ws && mkdir -p /tmp/ws && cp -R /work/. /tmp/ws && cp /judge/claims/" + c.ID + "/test_claim.py /tmp/ws/test_gauntlet_claim.py && cd /tmp/ws && "
	if install != "" {
		script += "(" + install + ") && "
	}
	script += strings.ReplaceAll(cmdTemplate, "{file}", "test_gauntlet_claim.py")
	outs, err := j.o.Runner.Run(ctx, RunSpec{Tree: dir, NoHidden: true, ClaimDir: claimDir, ClaimID: c.ID,
		Execs: []Exec{{Cmd: script, Report: m[1]}}})
	if err != nil {
		return false, "", err
	}
	if len(outs) != 1 {
		return false, "", fmt.Errorf("judge: runner returned %d results for 1 command", len(outs))
	}
	rep, err := ParseJUnit(outs[0].Report)
	if err != nil || len(rep.Cases) == 0 {
		return false, "the repro test collected no tests", nil
	}
	if _, failed := rep.Counts(false); failed == 0 {
		return false, "the repro test passes on the attempt", nil
	}
	return true, "fails on the attempt", nil
}
