package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"gauntlet/internal/api"
	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
	"gauntlet/internal/season"
)

func getJSON(t *testing.T, url string, out any) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("GET %s: %v", url, err)
		}
	}
	return resp.StatusCode
}

func post(t *testing.T, url string) int {
	t.Helper()
	resp, err := http.Post(url, "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// TestAPIFollowsALiveSeason starts a short fake season through the API,
// streams it over the WebSocket while it runs (pausing and resuming it on
// the way), then checks the read endpoints against the finished log.
func TestAPIFollowsALiveSeason(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a fake season in containers")
	}
	d := docker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	src, _ := filepath.Abs(filepath.Join("..", "seasons", "season0"))
	dir := filepath.Join(t.TempDir(), "season0")
	copyDir(t, src, dir)
	cfg, _ := os.ReadFile(filepath.Join(dir, "season0.fake.yaml"))
	variant := setKey(setKey(string(cfg), "generations", "1"), "max_rounds_per_generation", "3")
	variant = setKey(variant, "heldout_every", "0")
	if !strings.Contains(variant, "heldout_every") {
		variant = strings.Replace(variant, "evolution:\n", "evolution:\n  heldout_every: 0\n", 1)
	}
	os.WriteFile(filepath.Join(dir, "variant.yaml"), []byte(variant), 0o644)
	git, err := gitx.New(gitx.Options{ExcludesFile: filepath.Join(t.TempDir(), "excludes")})
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	var arena api.Arena
	srv := api.New(api.Options{Arena: arenaRef{&arena}, Families: map[string]string{}})
	ctl, err := season.NewController(season.RunOptions{Global: config.DefaultGlobal(), SeasonFile: filepath.Join(dir, "variant.yaml"),
		DataDir: data, Docker: d, Git: git}, srv)
	if err != nil {
		t.Fatal(err)
	}
	arena = ctl
	hs := httptest.NewServer(srv)
	defer hs.Close()
	base := hs.URL + "/api"

	if code := post(t, base+"/season/start"); code != 200 {
		t.Fatalf("start: %d", code)
	}
	if code := post(t, base+"/season/start"); code != 409 {
		t.Errorf("second start: %d, want 409", code)
	}
	// Wait for the run's store, then stream it.
	for deadline := time.Now().Add(2 * time.Minute); srv.Source() == nil; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the season never started")
		}
	}
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(hs.URL, "http")+"/ws/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)
	if code := post(t, base+"/season/pause"); code != 200 {
		t.Fatalf("pause: %d", code)
	}
	time.Sleep(300 * time.Millisecond)
	if code := post(t, base+"/season/resume"); code != 200 {
		t.Fatalf("resume: %d", code)
	}

	var streamed []events.Event
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("stream ended early after %d events: %v", len(streamed), err)
		}
		var e events.Event
		if err := json.Unmarshal(b, &e); err != nil {
			t.Fatal(err)
		}
		if len(streamed) > 0 && e.Seq != streamed[len(streamed)-1].Seq+1 {
			t.Fatalf("gap or duplicate: %d after %d", e.Seq, streamed[len(streamed)-1].Seq)
		}
		streamed = append(streamed, e)
		if e.Type == "SeasonEnded" {
			break
		}
	}
	<-ctl.Done()
	res, err := ctl.Result()
	if err != nil || res.Reason != "completed" {
		t.Fatalf("run: %+v %v", res, err)
	}
	if streamed[0].Seq != 1 || streamed[0].Type != "SeasonStarted" {
		t.Errorf("stream started with %d %s", streamed[0].Seq, streamed[0].Type)
	}

	var st api.StateResponse
	getJSON(t, base+"/state", &st)
	if st.Status != "ended" || st.Season == nil || !st.Season.Ended || st.Season.LastSeq != streamed[len(streamed)-1].Seq {
		t.Errorf("state = %+v", st)
	}
	var agents struct{ Agents []api.AgentOut }
	getJSON(t, base+"/agents", &agents)
	if len(agents.Agents) != 8 {
		t.Errorf("%d agents", len(agents.Agents))
	}
	var tickets struct {
		Tickets []struct {
			ID            string `json:"id"`
			State         string `json:"state"`
			MergedAttempt string `json:"merged_attempt"`
		}
	}
	getJSON(t, base+"/tickets", &tickets)
	if len(tickets.Tickets) < 20 {
		t.Errorf("%d tickets on the board", len(tickets.Tickets))
	}
	merged := ""
	for _, tk := range tickets.Tickets {
		if tk.State == "merged" && merged == "" {
			merged = tk.MergedAttempt
		}
	}
	if merged == "" {
		t.Fatal("no merged ticket")
	}
	var diff api.DiffResponse
	if code := getJSON(t, base+"/attempts/"+merged+"/diff", &diff); code != 200 || !strings.Contains(diff.Diff, "diff --git") || diff.Live {
		t.Errorf("diff of %s: %d %+v", merged, code, diff)
	}
	var lb struct{ Rows []map[string]any }
	getJSON(t, base+"/leaderboard?group=model&scope=season", &lb)
	if len(lb.Rows) == 0 {
		t.Error("empty leaderboard")
	}
	var gens struct{ Generations []map[string]any }
	getJSON(t, base+"/generations", &gens)
	if len(gens.Generations) != 1 || gens.Generations[0]["ended"] != true {
		t.Errorf("generations = %v", gens)
	}

	// The finished run can be served again read-only (gauntlet serve --replay).
	rsrc, closeSrc, err := season.ReplaySource(ctx, git, data, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSrc()
	if rsrc.State.Season().LastSeq != st.Season.LastSeq || len(rsrc.State.Agents()) != 8 {
		t.Errorf("replay state differs: %+v", rsrc.State.Season())
	}
}

type arenaRef struct{ a *api.Arena }

func (p arenaRef) Start(ctx context.Context) error { return (*p.a).Start(ctx) }
func (p arenaRef) Pause() error                    { return (*p.a).Pause() }
func (p arenaRef) Resume() error                   { return (*p.a).Resume() }
func (p arenaRef) Stop() error                     { return (*p.a).Stop() }
func (p arenaRef) Status() string                  { return (*p.a).Status() }
