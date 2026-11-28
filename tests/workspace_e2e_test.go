package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gauntlet/internal/api"
	"gauntlet/internal/config"
	"gauntlet/internal/gitx"
	"gauntlet/internal/llm"
	"gauntlet/internal/proj"
	"gauntlet/internal/workspace"
)

// mulPatch is what the fake agent writes for ticket W1.
const mulPatch = `diff --git a/calc.py b/calc.py
--- a/calc.py
+++ b/calc.py
@@ -1,2 +1,6 @@
 def add(a, b):
     return a + b
+
+
+def mul(a, b):
+    return a * b
diff --git a/tests/test_mul.py b/tests/test_mul.py
new file mode 100644
--- /dev/null
+++ b/tests/test_mul.py
@@ -0,0 +1,5 @@
+from calc import mul
+
+
+def test_mul():
+    assert mul(3, 4) == 12
`

type wsFixture struct{}

func (wsFixture) Patch(ticket string, sloppy bool) (string, bool) {
	if ticket == "W1" && !sloppy {
		return mulPatch, true
	}
	return "", false
}

// userGit runs the real git as the user would, in the user's repository.
func userGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=User", "-c", "user.email=user@example.com"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func apiCall(t *testing.T, method, url string, body any, out any) int {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, url, rd)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

type wsEnv struct {
	t      *testing.T
	ctx    context.Context
	user   string
	r      *workspace.Runner
	state  *proj.State
	base   string
	exited chan struct{} // closed when Run returns
	runErr *error
	stop   func() // stops the workspace and waits for Run
}

// newWorkspace creates the user's repository (with an untracked file and a
// local branch), workspace.yaml with the Season 0 image, and a running
// workspace served over HTTP.
func newWorkspace(t *testing.T, ctx context.Context, wrap func(llm.Client) llm.Client) *wsEnv {
	t.Helper()
	d := docker(t)
	user := filepath.Join(t.TempDir(), "calc")
	os.MkdirAll(filepath.Join(user, "tests"), 0o755)
	os.WriteFile(filepath.Join(user, "calc.py"), []byte("def add(a, b):\n    return a + b\n"), 0o644)
	os.WriteFile(filepath.Join(user, "tests", "test_add.py"), []byte("from calc import add\n\n\ndef test_add():\n    assert add(2, 3) == 5\n"), 0o644)
	os.WriteFile(filepath.Join(user, "README.md"), []byte("# calc\nA tiny calculator.\n"), 0o644)
	userGit(t, user, "init", "-q", "-b", "main")
	userGit(t, user, "add", "-A")
	userGit(t, user, "commit", "-q", "-m", "initial")
	userGit(t, user, "branch", "feature-x")
	os.WriteFile(filepath.Join(user, "notes.txt"), []byte("my notes\n"), 0o644)

	wsDir := t.TempDir()
	os.MkdirAll(filepath.Join(wsDir, "image"), 0o755)
	img, _ := os.ReadFile(filepath.Join("..", "seasons", "season0", "image", "Dockerfile"))
	os.WriteFile(filepath.Join(wsDir, "image", "Dockerfile"), img, 0o644)
	cfg := fmt.Sprintf(`repo: %s
base_branch: main
integration_branch: gauntlet/integration
image: { dockerfile: image/Dockerfile }
install_command: null
test_command: "python -m pytest -q -p no:cacheprovider --junitxml=/out/report.xml"
test_command_patterns: ["pytest"]
require_user_approval: true
budget: { max_usd: 50.00, per_request_max_usd: 5.00 }
economy: { starting_balance: 20000, base_rate: 4000 }
evolution: { generation_size: 10, elite_count: 1, eliminate_per_generation: 1, mutator_model: fake-good, model_pool: [fake-good] }
population:
  size: 2
  seeds:
    - { model: fake-good }
    - { model: fake-good, traits: { planning: detailed } }
ticket_writer_model: fake-good
prices:
  fake-good: { usd_per_mtok: { input: 1.00, output: 1.00 } }
`, user)
	cfgFile := filepath.Join(wsDir, "workspace.yaml")
	os.WriteFile(cfgFile, []byte(cfg), 0o644)

	g := config.DefaultGlobal()
	git, err := gitx.New(gitx.Options{ExcludesFile: filepath.Join(t.TempDir(), "excludes")})
	if err != nil {
		t.Fatal(err)
	}
	var client llm.Client
	client, err = llm.NewRouter(g, llm.NewFake(1, wsFixture{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if wrap != nil {
		client = wrap(client)
	}
	r, err := workspace.New(ctx, workspace.Options{Global: g, ConfigFile: cfgFile, DataDir: t.TempDir(), Docker: d, Git: git, LLM: client})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	state := proj.New()
	go proj.Follow(ctx, r.Store(), state)
	srv := api.New(api.Options{Workspace: r, Banner: r.Banner, AllowedHosts: []string{"127.0.0.1"}})
	srv.SetSource(&api.Source{RunID: r.ID(), Store: r.Store(), State: state, Repo: r.Repo(), RunDir: r.Dir(), Arm: "workspace"})
	hs := httptest.NewServer(srv)
	t.Cleanup(hs.Close)
	runCtx, stopRun := context.WithCancel(ctx)
	exited := make(chan struct{})
	runErr := new(error)
	go func() { _, *runErr = r.Run(runCtx); close(exited) }()
	stop := func() { stopRun(); <-exited }
	t.Cleanup(stop)
	return &wsEnv{t: t, ctx: ctx, user: user, r: r, state: state, base: hs.URL + "/api", exited: exited, runErr: runErr, stop: stop}
}

// request files a request and confirms its draft as is; it returns the ticket.
func (e *wsEnv) request(text string) string {
	e.t.Helper()
	var reply api.RequestReply
	if code := apiCall(e.t, "POST", e.base+"/requests", map[string]string{"text": text}, &reply); code != 201 {
		e.t.Fatalf("request: %d", code)
	}
	var created map[string]string
	if code := apiCall(e.t, "POST", e.base+"/requests/"+reply.RequestID+"/confirm", map[string]any{"draft": reply.Draft}, &created); code != 201 {
		e.t.Fatalf("confirm: %d", code)
	}
	return created["ticket_id"]
}

// awaiting waits for an approved attempt of ticket (not in skip) that the
// user can decide, and returns it.
func (e *wsEnv) awaiting(ticket string, skip map[string]bool) string {
	e.t.Helper()
	for deadline := time.Now().Add(6 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		var tk struct {
			Attempts []struct {
				ID     string `json:"id"`
				Review *struct {
					Verdict string `json:"verdict"`
				} `json:"review"`
			} `json:"attempts"`
		}
		apiCall(e.t, "GET", e.base+"/tickets/"+ticket, nil, &tk)
		for _, a := range tk.Attempts {
			if a.Review != nil && a.Review.Verdict == "approve" && !skip[a.ID] {
				return a.ID
			}
		}
	}
	e.t.Fatalf("no attempt of %s reached the user", ticket)
	return ""
}

// decide retries until the runner has published the attempt as waiting.
func (e *wsEnv) decide(attemptID, decision, reason string) {
	e.t.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if apiCall(e.t, "POST", e.base+"/attempts/"+attemptID+"/decision", map[string]string{"decision": decision, "reason": reason}, nil) == 200 {
			return
		}
	}
	e.t.Fatalf("could not %s %s", decision, attemptID)
}

// mergedCommit waits for ticket to merge.
func (e *wsEnv) mergedCommit(ticket string) string {
	e.t.Helper()
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		var tk struct {
			Ticket struct {
				State       string `json:"state"`
				MergeCommit string `json:"merge_commit"`
			} `json:"ticket"`
		}
		apiCall(e.t, "GET", e.base+"/tickets/"+ticket, nil, &tk)
		if tk.Ticket.State == "merged" {
			return tk.Ticket.MergeCommit
		}
	}
	e.t.Fatalf("%s never merged", ticket)
	return ""
}

// TestWorkspaceRequestToBranch is build step 13's acceptance: with the fake
// provider, a request becomes a draft, the draft a ticket, an agent's
// attempt waits for the user, the user accepts, it merges into the
// integration branch, and branch gauntlet/W1 is pushed to the user's
// repository, which is otherwise untouched.
func TestWorkspaceRequestToBranch(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs agents and judges in containers")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	e := newWorkspace(t, ctx, nil)
	user, r, state, base := e.user, e.r, e.state, e.base
	headBefore := userGit(t, user, "rev-parse", "HEAD")
	statusBefore := userGit(t, user, "status", "--porcelain")

	// 1. The request becomes a draft.
	var reply api.RequestReply
	if code := apiCall(t, "POST", base+"/requests", map[string]string{"text": "Add a mul function to calc.py"}, &reply); code != 201 {
		t.Fatalf("request: %d", code)
	}
	if reply.RequestID != "R1" || reply.Draft.Title != "Add a mul function to calc.py" || reply.Draft.Bounty <= 0 {
		t.Fatalf("draft = %+v", reply)
	}
	// 2. The user edits and confirms it.
	reply.Draft.AcceptanceCriteria = append(reply.Draft.AcceptanceCriteria, "mul(3, 4) == 12")
	var created map[string]string
	if code := apiCall(t, "POST", base+"/requests/R1/confirm", map[string]any{"draft": reply.Draft}, &created); code != 201 || created["ticket_id"] != "W1" {
		t.Fatalf("confirm: %d %v", code, created)
	}
	if code := apiCall(t, "POST", base+"/requests/R1/confirm", map[string]any{"draft": reply.Draft}, nil); code != 409 {
		t.Errorf("confirming twice: %d", code)
	}

	// 3. An attempt passes the gate and review, and waits for the user.
	var attemptID string
	for deadline := time.Now().Add(6 * time.Minute); ; time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatal("no attempt reached the user")
		}
		select {
		case <-e.exited:
			t.Fatalf("the workspace stopped: %v", *e.runErr)
		default:
		}
		var tk struct {
			Attempts []struct {
				ID     string `json:"id"`
				State  string `json:"state"`
				Review *struct {
					Verdict string `json:"verdict"`
				} `json:"review"`
			} `json:"attempts"`
		}
		apiCall(t, "GET", base+"/tickets/W1", nil, &tk)
		for _, a := range tk.Attempts {
			if a.Review != nil && a.Review.Verdict == "approve" {
				attemptID = a.ID
			}
		}
		if attemptID != "" && apiCall(t, "POST", base+"/attempts/"+attemptID+"/decision", map[string]string{"decision": "accept"}, nil) == 200 {
			break
		}
	}
	// Nothing was pushed before the user accepted... and now it merges.
	var merged string
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatal("W1 never merged")
		}
		var tk struct {
			Ticket struct {
				State       string `json:"state"`
				MergeCommit string `json:"merge_commit"`
			} `json:"ticket"`
		}
		apiCall(t, "GET", base+"/tickets/W1", nil, &tk)
		if tk.Ticket.State == "merged" {
			merged = tk.Ticket.MergeCommit
			break
		}
	}
	var att struct {
		Attempt struct {
			Gates []struct {
				Passed  bool `json:"passed"`
				Visible struct {
					Passed, Failed int
				} `json:"visible"`
			} `json:"gates"`
		} `json:"attempt"`
	}
	apiCall(t, "GET", base+"/attempts/"+attemptID, nil, &att)
	if g := att.Attempt.Gates; len(g) == 0 || !g[0].Passed || g[0].Visible.Passed != 2 || g[0].Visible.Failed != 0 {
		t.Errorf("the gate should run the user's suite (test_add + test_mul): %+v", g)
	}
	e.stop()

	// 4. The integration branch (in the clone) has the squash merge with trailers.
	clone := r.Repo()
	tip, _ := clone.RevParse(ctx, "gauntlet/integration")
	if tip != merged {
		t.Errorf("integration tip %s, merge commit %s", tip, merged)
	}
	if tr, _ := clone.Trailers(ctx, merged); tr["Gauntlet-Ticket"] != "W1" || tr["Gauntlet-Attempt"] != attemptID {
		t.Errorf("trailers = %v", tr)
	}
	// 5. The user's repository got branch gauntlet/W1 at the merge, and nothing else changed.
	if got := userGit(t, user, "rev-parse", "gauntlet/W1"); got != merged {
		t.Errorf("gauntlet/W1 = %s, want %s", got, merged)
	}
	if out := userGit(t, user, "show", "gauntlet/W1:calc.py"); !strings.Contains(out, "def mul(a, b):") {
		t.Errorf("calc.py on gauntlet/W1:\n%s", out)
	}
	if branches := userGit(t, user, "branch", "--format=%(refname:short)"); branches != "feature-x\ngauntlet/W1\nmain" {
		t.Errorf("user branches:\n%s", branches)
	}
	if h := userGit(t, user, "rev-parse", "HEAD"); h != headBefore {
		t.Errorf("the user's HEAD moved: %s -> %s", headBefore, h)
	}
	if s := userGit(t, user, "status", "--porcelain"); s != statusBefore {
		t.Errorf("the user's working copy changed:\n%s\nwas:\n%s", s, statusBefore)
	}
	if main := userGit(t, user, "rev-parse", "main"); main != headBefore {
		t.Errorf("the user's main moved")
	}
	// The event log shows the whole flow.
	evs := map[string]int{}
	st := state
	for _, e := range []string{"UserRequestReceived", "TicketDraftProposed", "TicketCreated", "AttemptStarted", "GateRun",
		"ReviewSubmitted", "UserDecision", "MergeSucceeded", "RegressionRun"} {
		evs[e] = 0
	}
	all, _ := readAllEvents(ctx, r)
	for _, e := range all {
		if _, ok := evs[e]; ok {
			evs[e]++
		}
	}
	for k, v := range evs {
		if v == 0 {
			t.Errorf("no %s event", k)
		}
	}
	if st.Season().Mode != "workspace" {
		t.Errorf("season mode %q", st.Season().Mode)
	}
}

func readAllEvents(ctx context.Context, r *workspace.Runner) ([]string, error) {
	evs, err := r.Store().ReadFrom(ctx, 1, 0)
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Type
	}
	return out, err
}

// TestWorkspaceRejectRebaseAndBugReport covers the other user paths: a
// rejected attempt reopens its ticket with the reason; when the user moves
// main, the integration branch is replayed onto it; an accepted attempt
// merges on top; a bug report claws back the payment and opens a fix ticket.
func TestWorkspaceRejectRebaseAndBugReport(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs agents and judges in containers")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	e := newWorkspace(t, ctx, nil)
	ticket := e.request("Add a mul function to calc.py")

	first := e.awaiting(ticket, nil)
	if code := apiCall(t, "POST", e.base+"/attempts/"+first+"/decision", map[string]string{"decision": "reject"}, nil); code != 400 {
		t.Errorf("reject without a reason: %d", code)
	}
	e.decide(first, "reject", "please also keep add() untouched")

	// The user commits to main while the ticket is reopened.
	os.WriteFile(filepath.Join(e.user, "README.md"), []byte("# calc\nA tiny calculator, now documented.\n"), 0o644)
	userGit(t, e.user, "commit", "-q", "-am", "docs")
	userMain := userGit(t, e.user, "rev-parse", "main")

	second := e.awaiting(ticket, map[string]bool{first: true})
	e.decide(second, "accept", "")
	merged := e.mergedCommit(ticket)

	// The merge sits on top of the user's new main.
	if out := userGit(t, e.user, "merge-base", "--is-ancestor", userMain, "gauntlet/"+ticket); out != "" {
		t.Errorf("merge-base output %q", out)
	}
	if got := userGit(t, e.user, "rev-parse", "gauntlet/"+ticket); got != merged {
		t.Errorf("gauntlet/%s = %s, want %s", ticket, got, merged)
	}
	if out := userGit(t, e.user, "show", "gauntlet/"+ticket+":README.md"); !strings.Contains(out, "now documented") {
		t.Errorf("the pushed branch lacks the user's commit:\n%s", out)
	}

	// A bug report on the merged ticket.
	if code := apiCall(t, "POST", e.base+"/tickets/"+ticket+"/bug", map[string]string{"text": "mul(0, 5) crashes"}, nil); code != 201 {
		t.Fatalf("bug report: %d", code)
	}
	if code := apiCall(t, "POST", e.base+"/tickets/W99/bug", map[string]string{"text": "x"}, nil); code != 404 {
		t.Errorf("bug report on an unknown ticket: %d", code)
	}
	var types map[string]int
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		types = map[string]int{}
		evs, _ := e.r.Store().ReadFrom(ctx, 1, 0)
		for _, ev := range evs {
			types[ev.Type]++
			if ev.Type == "BugAttributed" && strings.Contains(string(ev.Payload), `"user_report"`) {
				types["user_report"]++
			}
			if ev.Type == "Transfer" && strings.Contains(string(ev.Payload), `"clawback"`) {
				types["clawback"]++
			}
			if ev.Type == "TicketReopened" && strings.Contains(string(ev.Payload), `"user_rejected"`) {
				types["reopened_rejected"]++
			}
			if ev.Type == "AttemptFailed" && strings.Contains(string(ev.Payload), `"user_rejected"`) {
				types["failed_rejected"]++
			}
		}
		if types["user_report"] > 0 {
			break
		}
	}
	for _, k := range []string{"UserBugReport", "user_report", "clawback", "reopened_rejected", "failed_rejected"} {
		if types[k] == 0 {
			t.Errorf("no %s in the event log (%v)", k, types)
		}
	}
	if tk, ok := e.state.Ticket("FIX-001"); !ok || tk.Kind != "fix" || !strings.Contains(tk.Description, "mul(0, 5) crashes") {
		t.Errorf("fix ticket = %+v %v", tk, ok)
	}
}

// disputing makes every reviewer file a claim whose repro fails on the
// change, and every author dispute it.
type disputing struct{ inner llm.Client }

const failingRepro = "from calc import mul\n\n\ndef test_zero():\n    assert mul(0, 5) == 1\n"

func (c disputing) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	meta := map[string]string{}
	for k, v := range req.Meta {
		meta[k] = v
	}
	switch {
	case meta[llm.MetaPurpose] == "review" && meta[llm.MetaClaimReply] != "":
		req.Model = llm.FakeSloppy // a fake that disputes
	case meta[llm.MetaPurpose] == "review":
		meta[llm.MetaFakeClaimTest] = failingRepro
	}
	req.Meta = meta
	return c.inner.Complete(ctx, req)
}

// TestWorkspaceDisputedClaim: a claim that reproduces but that the author
// disputes waits for the user; "not a bug" rejects it (the reviewer pays the
// claim fee) and the user can still accept the attempt.
func TestWorkspaceDisputedClaim(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs agents and judges in containers")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	e := newWorkspace(t, ctx, func(c llm.Client) llm.Client { return disputing{c} })
	ticket := e.request("Add a mul function to calc.py")

	var attemptID, claimID string
	for deadline := time.Now().Add(6 * time.Minute); claimID == "" && time.Now().Before(deadline); time.Sleep(time.Second) {
		var tk struct {
			Attempts []struct {
				ID     string `json:"id"`
				Review *struct {
					Verdict string `json:"verdict"`
					Claims  []struct {
						ID     string `json:"claim_id"`
						Status string `json:"status"`
					} `json:"claims"`
				} `json:"review"`
			} `json:"attempts"`
		}
		apiCall(t, "GET", e.base+"/tickets/"+ticket, nil, &tk)
		for _, a := range tk.Attempts {
			if a.Review == nil {
				continue
			}
			for _, c := range a.Review.Claims {
				if c.Status == "submitted" && apiCall(t, "POST", e.base+"/claims/"+c.ID+"/decision",
					map[string]string{"decision": "invalid"}, nil) == 200 {
					attemptID, claimID = a.ID, c.ID
				}
			}
		}
	}
	if claimID == "" {
		t.Fatal("no disputed claim reached the user")
	}
	if code := apiCall(t, "POST", e.base+"/claims/"+claimID+"/decision", map[string]string{"decision": "maybe"}, nil); code != 400 {
		t.Errorf("bad claim decision: %d", code)
	}
	e.decide(attemptID, "accept", "")
	e.mergedCommit(ticket)
	evs, _ := e.r.Store().ReadFrom(ctx, 1, 0)
	var rejected, fee bool
	for _, ev := range evs {
		p := string(ev.Payload)
		rejected = rejected || (ev.Type == "BugClaimRejected" && strings.Contains(p, claimID) && strings.Contains(p, "not a bug"))
		fee = fee || (ev.Type == "Transfer" && strings.Contains(p, `"claim_fee"`) && strings.Contains(p, claimID))
	}
	if !rejected || !fee {
		t.Errorf("claim rejected by the user: %v, claim fee charged: %v", rejected, fee)
	}
}
