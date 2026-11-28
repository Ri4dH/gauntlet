package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// call makes a request against the handler and decodes the JSON response.
func call(t *testing.T, h http.Handler, method, path, body string, hdr ...string) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	var out map[string]any
	if ct := rr.Header().Get("Content-Type"); strings.HasPrefix(ct, "application/json") {
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s: invalid JSON %q", method, path, rr.Body.String())
		}
	}
	return rr.Code, out
}

// keys fails unless m has every key.
func keys(t *testing.T, what string, m any, want ...string) {
	t.Helper()
	obj, ok := m.(map[string]any)
	if !ok {
		t.Fatalf("%s is %T, not an object", what, m)
	}
	for _, k := range want {
		if _, ok := obj[k]; !ok {
			t.Errorf("%s has no %q (keys: %v)", what, k, obj)
		}
	}
}

func list(t *testing.T, what string, v any) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("%s is %T, not a list", what, v)
	}
	return l
}

// TestContractReadEndpoints checks the shape and content of every GET.
func TestContractReadEndpoints(t *testing.T) {
	s, _, _ := newTestServer(t, Options{})
	code, st := call(t, s, "GET", "/api/state", "")
	if code != 200 {
		t.Fatalf("state: %d", code)
	}
	keys(t, "state", st, "status", "mode", "run_id", "season", "generation", "round", "spend_usd", "cap_usd", "model_families", "family_colors")
	keys(t, "state.season", st["season"], "season_id", "seed", "control", "last_seq", "ended")
	if st["mode"] != "arena" || st["generation"] != 1.0 || st["round"] != 1.0 || st["cap_usd"] != 25.0 || st["status"] != "running" {
		t.Errorf("state = %v", st)
	}

	_, ag := call(t, s, "GET", "/api/agents", "")
	agents := list(t, "agents", ag["agents"])
	if len(agents) != 2 {
		t.Fatalf("agents = %v", agents)
	}
	keys(t, "agent", agents[0], "id", "name", "slot", "genome_id", "genome", "model", "family", "alive", "state", "balance", "stats", "generation_stats")
	keys(t, "agent.stats", agents[0].(map[string]any)["stats"], "tickets_merged", "attempts", "merge_rate", "escaped_bugs",
		"escaped_per_merged", "bugs_caught", "tokens_total", "cost_total", "cost_per_merged", "profit", "rounds_survived",
		"generations_survived", "subcontracts_given", "subcontracts_taken", "subcontract_acceptance_rate")
	a01 := agents[0].(map[string]any)
	if a01["id"] != "a01" || a01["balance"] != 22988.0 || a01["family"] != "other" ||
		a01["stats"].(map[string]any)["tickets_merged"] != 1.0 || a01["stats"].(map[string]any)["profit"] != 2988.0 {
		t.Errorf("a01 = %v", a01)
	}

	code, one := call(t, s, "GET", "/api/agents/a02", "")
	if code != 200 || one["agent"].(map[string]any)["name"] != "calm-heron-g1" {
		t.Errorf("agent a02: %d %v", code, one)
	}

	_, tk := call(t, s, "GET", "/api/tickets", "")
	tickets := list(t, "tickets", tk["tickets"])
	keys(t, "ticket", tickets[0], "id", "kind", "title", "difficulty", "bounty", "deps", "state", "assignees", "bids", "attempts")
	cols := tk["columns"].(map[string]any)
	if len(list(t, "merged", cols["merged"])) != 1 || len(list(t, "created", cols["created"])) != 1 {
		t.Errorf("columns = %v", cols)
	}

	_, td := call(t, s, "GET", "/api/tickets/T01", "")
	keys(t, "ticket detail", td, "ticket", "attempts", "subcontracts")
	bids := list(t, "bids", td["ticket"].(map[string]any)["bids"])
	if len(bids) != 2 || bids[0].(map[string]any)["won"] != true || bids[1].(map[string]any)["declined"] != "low_confidence" {
		t.Errorf("bids = %v", bids)
	}
	if td["ticket"].(map[string]any)["description"] != "add AMOUNT CATEGORY" {
		t.Errorf("ticket detail lacks the description: %v", td["ticket"])
	}

	_, at := call(t, s, "GET", "/api/attempts/g1-r1-T01-a01", "")
	keys(t, "attempt", at["attempt"], "id", "ticket_id", "agent_id", "state", "steps", "gates", "review", "violations",
		"conflicts", "base_commit", "head_commit", "merge_commit", "tokens", "cost")
	att := at["attempt"].(map[string]any)
	claims := list(t, "claims", att["review"].(map[string]any)["claims"])
	if att["state"] != "merged" || len(list(t, "gates", att["gates"])) != 1 || len(claims) != 1 ||
		claims[0].(map[string]any)["status"] != "rejected" || att["cost"] != 12.0 {
		t.Errorf("attempt = %v", att)
	}

	_, diff := call(t, s, "GET", "/api/attempts/g1-r1-T01-a01/diff", "")
	keys(t, "diff", diff, "attempt_id", "base_commit", "head_commit", "live", "diff")
	if !strings.Contains(diff["diff"].(string), "+head1") {
		t.Errorf("diff = %v", diff)
	}

	for _, q := range []string{"", "?group=model", "?group=lineage&scope=season", "?scope=season"} {
		code, lb := call(t, s, "GET", "/api/leaderboard"+q, "")
		rows := list(t, "rows", lb["rows"])
		if code != 200 || len(rows) == 0 {
			t.Fatalf("leaderboard%s: %d %v", q, code, lb)
		}
		keys(t, "row", rows[0], "key", "label", "agents", "metrics")
	}
	_, lb := call(t, s, "GET", "/api/leaderboard", "")
	if r := list(t, "rows", lb["rows"])[0].(map[string]any); r["key"] != "a01" {
		t.Errorf("profit sort: first row %v", r)
	}

	_, ln := call(t, s, "GET", "/api/lineage", "")
	keys(t, "lineage", ln, "nodes", "edges", "roots")
	if len(list(t, "nodes", ln["nodes"])) != 2 {
		t.Errorf("lineage = %v", ln)
	}

	_, gens := call(t, s, "GET", "/api/generations", "")
	rows := list(t, "generations", gens["generations"])
	if len(rows) != 1 || rows[0].(map[string]any)["ended"] != true {
		t.Fatalf("generations = %v", gens)
	}
	keys(t, "generation stats", rows[0].(map[string]any)["stats"], "completion", "tickets_merged", "cost_per_merged_ticket",
		"escaped_bugs_per_merged_ticket", "total_cost_usd", "heldout_pass_rate", "heldout_cost_per_pass",
		"population_composition", "system_cost_usd")
	if _, has := gens["controls"]; has {
		t.Error("controls are only included with include=control")
	}
	_, gc := call(t, s, "GET", "/api/generations?include=control", "")
	if len(list(t, "controls", gc["controls"])) != 0 {
		t.Errorf("controls = %v", gc["controls"])
	}
}

// TestContractErrors checks status codes for bad input and unavailable actions.
func TestContractErrors(t *testing.T) {
	s, _, _ := newTestServer(t, Options{})
	big := `{"text":"` + strings.Repeat("x", maxBody) + `"}`
	cases := []struct {
		method, path, body string
		ct                 string
		want               int
	}{
		{"GET", "/api/agents/nobody", "", "", 404},
		{"GET", "/api/agents/a%20b", "", "", 400},
		{"GET", "/api/tickets/T99", "", "", 404},
		{"GET", "/api/attempts/nope", "", "", 404},
		{"GET", "/api/attempts/nope/diff", "", "", 404},
		{"GET", "/api/leaderboard?group=team", "", "", 400},
		{"GET", "/api/leaderboard?scope=forever", "", "", 400},
		{"GET", "/api/generations?include=all", "", "", 400},
		{"GET", "/api/genomes/g_1/export?format=pdf", "", "", 400},
		{"GET", "/api/genomes/g_1/export?format=yaml", "", "", 501},
		{"GET", "/api/nothing", "", "", 404},
		{"DELETE", "/api/agents", "", "", 405},
		{"POST", "/api/season/start", "", "", 409},
		{"POST", "/api/season/explode", "", "", 409},
		{"POST", "/api/requests", `{"text":"add a thing"}`, "text/plain", 415},
		{"POST", "/api/requests", `{"text":`, "application/json", 400},
		{"POST", "/api/requests", `{"text":"x","extra":1}`, "application/json", 400},
		{"POST", "/api/requests", `{"text":"x"}{"text":"y"}`, "application/json", 400},
		{"POST", "/api/requests", `{"text":"   "}`, "application/json", 400},
		{"POST", "/api/requests", big, "application/json", 413},
		{"POST", "/api/requests", `{"text":"add a thing"}`, "application/json", 409},
		{"POST", "/api/requests/r1/confirm", `{"draft":{"title":"","description":"d","difficulty":1}}`, "application/json", 400},
		{"POST", "/api/requests/r1/confirm", `{"draft":{"title":"t","description":"d","difficulty":9}}`, "application/json", 400},
		{"POST", "/api/attempts/a1/decision", `{"decision":"maybe"}`, "application/json", 400},
		{"POST", "/api/attempts/a1/decision", `{"decision":"reject"}`, "application/json", 400},
		{"POST", "/api/attempts/a1/decision", `{"decision":"accept"}`, "application/json", 409},
		{"POST", "/api/tickets/T01/bug", `{"text":""}`, "application/json", 400},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		if c.ct != "" {
			req.Header.Set("Content-Type", c.ct)
		}
		rr := httptest.NewRecorder()
		s.ServeHTTP(rr, req)
		if rr.Code != c.want {
			t.Errorf("%s %s %.40s: got %d, want %d (%s)", c.method, c.path, c.body, rr.Code, c.want, rr.Body.String())
		}
		if rr.Code >= 400 {
			var e errorBody
			if json.Unmarshal(rr.Body.Bytes(), &e) != nil || e.Error == "" {
				t.Errorf("%s %s: error body %q is not {\"error\": ...}", c.method, c.path, rr.Body.String())
			}
		}
	}

	empty := New(Options{AllowedHosts: []string{"example.com"}})
	if code, st := call(t, empty, "GET", "/api/state", ""); code != 200 || st["status"] != "idle" || st["season"] != nil {
		t.Errorf("state without a season: %d %v", code, st)
	}
	if code, _ := call(t, empty, "GET", "/api/agents", ""); code != 409 {
		t.Errorf("agents without a season: %d", code)
	}
}

func TestAuthAndHostChecks(t *testing.T) {
	s, _, _ := newTestServer(t, Options{AuthToken: "s3cret-token"})
	for _, c := range []struct {
		hdr  []string
		want int
	}{
		{nil, 401},
		{[]string{"Authorization", "Bearer wrong"}, 401},
		{[]string{"Authorization", "s3cret-token"}, 401},
		{[]string{"Authorization", "Bearer s3cret-token"}, 200},
	} {
		if code, _ := call(t, s, "GET", "/api/state", "", c.hdr...); code != c.want {
			t.Errorf("auth %v: got %d, want %d", c.hdr, code, c.want)
		}
	}
	// The token never goes in a query string, except on the WebSocket.
	if code, _ := call(t, s, "GET", "/api/state?access_token=s3cret-token", ""); code != 401 {
		t.Errorf("query token on REST: %d", code)
	}

	// The UI's static files load without the token (a page load cannot carry
	// it); the API and the event stream still need it.
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ui")) })
	withUI, _, _ := newTestServer(t, Options{AuthToken: "s3cret-token", Static: ui})
	for path, want := range map[string]int{"/": 200, "/assets/app.js": 200, "/api/state": 401, "/api/nope": 401, "/ws/events": 401,
		"/api/../api/state": 401} {
		if code, _ := call(t, withUI, "GET", path, ""); code != want {
			t.Errorf("with a UI, GET %s: %d, want %d", path, code, want)
		}
	}
	foreign := httptest.NewRequest("GET", "/", nil)
	foreign.Host = "evil.example"
	rr0 := httptest.NewRecorder()
	uiOpen, _, _ := newTestServer(t, Options{Static: ui})
	uiOpen.ServeHTTP(rr0, foreign)
	if rr0.Code != 403 {
		t.Errorf("the UI on a foreign Host without a token: %d", rr0.Code)
	}

	open, _, _ := newTestServer(t, Options{})
	req := httptest.NewRequest("GET", "/api/state", nil)
	req.Host = "evil.example:7420"
	rr := httptest.NewRecorder()
	open.ServeHTTP(rr, req)
	if rr.Code != 403 {
		t.Errorf("foreign Host without a token: %d (DNS-rebinding protection)", rr.Code)
	}
	for _, h := range []string{"localhost:7420", "127.0.0.1:7420", "[::1]:7420"} {
		req := httptest.NewRequest("GET", "/api/state", nil)
		req.Host = h
		rr := httptest.NewRecorder()
		open.ServeHTTP(rr, req)
		if rr.Code != 200 {
			t.Errorf("Host %s: %d", h, rr.Code)
		}
	}
}

// fakeArena records transitions like the season controller.
type fakeArena struct{ status string }

func (a *fakeArena) Start(context.Context) error { return a.move("idle", "running") }
func (a *fakeArena) Pause() error                { return a.move("running", "paused") }
func (a *fakeArena) Resume() error               { return a.move("paused", "running") }
func (a *fakeArena) Stop() error                 { return a.move("running", "ended") }
func (a *fakeArena) Status() string              { return a.status }
func (a *fakeArena) move(from, to string) error {
	if a.status != from {
		return fmt.Errorf("%w: the season is %s", ErrConflict, a.status)
	}
	a.status = to
	return nil
}

func TestSeasonControls(t *testing.T) {
	arena := &fakeArena{status: "idle"}
	s, _, _ := newTestServer(t, Options{Arena: arena})
	for _, step := range []struct {
		action string
		code   int
		status string
	}{
		{"pause", 409, "idle"}, {"start", 200, "running"}, {"start", 409, "running"}, {"pause", 200, "paused"},
		{"resume", 200, "running"}, {"stop", 200, "ended"}, {"resume", 409, "ended"},
	} {
		code, body := call(t, s, "POST", "/api/season/"+step.action, "")
		if code != step.code || arena.status != step.status {
			t.Fatalf("%s: %d %v, status %s", step.action, code, body, arena.status)
		}
		if code == 200 && body["status"] != step.status {
			t.Errorf("%s returned %v", step.action, body)
		}
	}
	if _, st := call(t, s, "GET", "/api/state", ""); st["status"] != "ended" {
		t.Errorf("state status = %v", st["status"])
	}
}

// fakeWorkspace answers the Workspace endpoints.
type fakeWorkspace struct{ decided []string }

func (f *fakeWorkspace) Request(_ context.Context, text string) (RequestReply, error) {
	return RequestReply{RequestID: "REQ-001", Draft: Draft{Title: text, Description: text, Difficulty: 1}}, nil
}
func (f *fakeWorkspace) Confirm(_ context.Context, id string, d Draft) (string, error) {
	if id != "REQ-001" {
		return "", fmt.Errorf("%w: unknown request", ErrNotFound)
	}
	return "W001", nil
}
func (f *fakeWorkspace) Decide(_ context.Context, id, decision, reason string) error {
	f.decided = append(f.decided, id+":"+decision+":"+reason)
	return nil
}
func (f *fakeWorkspace) ReportBug(context.Context, string, string) error { return nil }
func (f *fakeWorkspace) DecideClaim(context.Context, string, bool) error { return nil }

func TestWorkspaceEndpoints(t *testing.T) {
	ws := &fakeWorkspace{}
	s, _, _ := newTestServer(t, Options{Workspace: ws})
	code, r := call(t, s, "POST", "/api/requests", `{"text":"add a stats command"}`)
	if code != 201 || r["request_id"] != "REQ-001" {
		t.Fatalf("request: %d %v", code, r)
	}
	keys(t, "draft", r["draft"], "title", "description", "acceptance_criteria", "difficulty", "bounty")
	draft := `{"draft":{"title":"Stats","description":"Add stats","acceptance_criteria":["prints count"],"difficulty":2,"bounty":0}}`
	if code, r := call(t, s, "POST", "/api/requests/REQ-001/confirm", draft); code != 201 || r["ticket_id"] != "W001" {
		t.Errorf("confirm: %d %v", code, r)
	}
	if code, _ := call(t, s, "POST", "/api/requests/REQ-404/confirm", draft); code != 404 {
		t.Errorf("confirm unknown request: %d", code)
	}
	if code, _ := call(t, s, "POST", "/api/attempts/g1-r1-T01-a01/decision", `{"decision":"reject","reason":"wrong output"}`); code != 200 {
		t.Errorf("decision: %d", code)
	}
	if code, _ := call(t, s, "POST", "/api/tickets/T01/bug", `{"text":"crashes on empty db"}`); code != 201 {
		t.Errorf("bug: %d", code)
	}
	if len(ws.decided) != 1 || ws.decided[0] != "g1-r1-T01-a01:reject:wrong output" {
		t.Errorf("decisions = %v", ws.decided)
	}
	if _, st := call(t, s, "GET", "/api/state", ""); st["mode"] != "arena" {
		// The loaded log is an Arena season; the log's mode wins.
		t.Errorf("mode = %v", st["mode"])
	}
}
