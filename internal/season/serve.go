package season

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"sync"

	"gauntlet/internal/api"
	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
	"gauntlet/internal/proj"
	"gauntlet/internal/work"
)

// runIDRe parses run IDs: <season>-s<seed>-<arm>-<NNN>.
var runIDRe = regexp.MustCompile(`^([a-z0-9][a-z0-9_-]*)-s(-?\d+)-(evolution|respawn|static)-(\d{3,4})$`)

// ParseRunID splits a run ID into season name, seed and arm.
func ParseRunID(id string) (name string, seed int64, arm string, ok bool) {
	m := runIDRe.FindStringSubmatch(id)
	if m == nil {
		return "", 0, "", false
	}
	seed, err := strconv.ParseInt(m[2], 10, 64)
	return m[1], seed, m[3], err == nil
}

// ControlRuns returns, for each arm other than exclude, the generation rows
// of the latest run of the same season and seed under dataDir/runs.
func ControlRuns(ctx context.Context, dataDir, name string, seed int64, exclude string) []api.ControlRun {
	entries, err := os.ReadDir(filepath.Join(dataDir, "runs"))
	if err != nil {
		return nil
	}
	latest := map[string]string{}
	for _, e := range entries {
		n, s, arm, ok := ParseRunID(e.Name())
		if !ok || n != name || s != seed || arm == exclude || !e.IsDir() {
			continue
		}
		if e.Name() > latest[arm] {
			latest[arm] = e.Name()
		}
	}
	arms := make([]string, 0, len(latest))
	for arm := range latest {
		arms = append(arms, arm)
	}
	sort.Strings(arms)
	var out []api.ControlRun
	for _, arm := range arms {
		id := latest[arm]
		st, err := events.OpenSQLite(filepath.Join(dataDir, "runs", id, "events.db"))
		if err != nil {
			continue
		}
		evs, err := events.ReadAll(ctx, st, 1)
		st.Close()
		if err != nil {
			continue
		}
		out = append(out, api.ControlRun{RunID: id, Arm: arm, Generations: proj.Build(evs).Generations()})
	}
	return out
}

// ReplaySource opens a finished run read-only for the API.
func ReplaySource(ctx context.Context, git *gitx.Git, dataDir, runID string) (*api.Source, func(), error) {
	name, seed, arm, ok := ParseRunID(runID)
	if !ok {
		return nil, nil, fmt.Errorf("invalid run ID %q", runID)
	}
	dir := filepath.Join(dataDir, "runs", runID)
	store, err := events.OpenSQLite(filepath.Join(dir, "events.db"))
	if err != nil {
		return nil, nil, err
	}
	evs, err := events.ReadAll(ctx, store, 1)
	if err != nil {
		store.Close()
		return nil, nil, err
	}
	src := &api.Source{RunID: runID, Store: store, State: proj.Build(evs), RunDir: dir, Arm: arm, Season: name, Replay: true,
		Control: func() []api.ControlRun { return ControlRuns(context.Background(), dataDir, name, seed, arm) }}
	if repo, err := git.Open(filepath.Join(dir, "repo")); err == nil {
		src.Repo = repo
	}
	return src, func() { store.Close() }, nil
}

// Controller runs one Arena season at a time for the API
// (POST /api/season/start|pause|resume|stop). It implements api.Arena.
type Controller struct {
	opts   RunOptions
	server *api.Server
	capUSD float64
	name   string

	mu     sync.Mutex
	status string
	cancel context.CancelFunc
	pause  *work.Pause
	done   chan struct{}
	follow context.CancelFunc
	last   Result
	err    error
}

// NewController returns a controller that starts runs with opts and shows
// them on server.
func NewController(opts RunOptions, server *api.Server) (*Controller, error) {
	s, err := config.LoadSeason(opts.SeasonFile)
	if err != nil {
		return nil, err
	}
	return &Controller{opts: opts, server: server, capUSD: s.Budget.MaxUSD, name: s.Name, status: "idle"}, nil
}

// Status implements api.Arena.
func (c *Controller) Status() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// Result returns the last finished run and its error.
func (c *Controller) Result() (Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last, c.err
}

// Done returns a channel closed when the current run finishes (nil if none).
func (c *Controller) Done() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.done
}

// Start implements api.Arena: it starts a new run in the background.
func (c *Controller) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status == "running" || c.status == "paused" || c.status == "stopping" {
		return fmt.Errorf("%w: a season is already running", api.ErrConflict)
	}
	runCtx, cancel := context.WithCancel(ctx)
	c.cancel, c.pause, c.done, c.status = cancel, work.NewPause(), make(chan struct{}), "running"
	opts := c.opts
	opts.Pause = c.pause
	state := proj.New()
	arm := "evolution"
	if opts.Control != "" && opts.Control != "none" {
		arm = opts.Control
	}
	opts.Started = func(runID, dir string, store events.Store, repo *gitx.Repo) {
		fctx, fcancel := context.WithCancel(context.Background())
		c.mu.Lock()
		c.follow = fcancel
		c.mu.Unlock()
		go proj.Follow(fctx, store, state)
		seed := c.opts.Seed
		if _, s, _, ok := ParseRunID(runID); ok {
			seed = s
		}
		c.server.SetSource(&api.Source{RunID: runID, Store: store, State: state, Repo: repo, RunDir: dir, CapUSD: c.capUSD,
			Arm: arm, Season: c.name, Control: func() []api.ControlRun {
				return ControlRuns(context.Background(), c.opts.DataDir, c.name, seed, arm)
			}})
	}
	done := c.done
	go func() {
		res, err := Run(runCtx, opts)
		c.mu.Lock()
		if c.follow != nil {
			c.follow()
		}
		c.last, c.err, c.status = res, err, "ended"
		c.mu.Unlock()
		// The run closed its store: serve the finished log read-only.
		if cur := c.server.Source(); res.Dir != "" && cur != nil {
			if store, oerr := events.OpenSQLite(filepath.Join(res.Dir, "events.db")); oerr == nil {
				if evs, rerr := events.ReadAll(context.Background(), store, state.LastSeq()+1); rerr == nil {
					for _, e := range evs {
						state.Apply(e)
					}
				}
				src := *cur
				src.Store = store
				c.server.SetSource(&src)
			}
		}
		cancel()
		close(done)
	}()
	return nil
}

// Pause implements api.Arena (effective at the next round boundary).
func (c *Controller) Pause() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status != "running" {
		return fmt.Errorf("%w: the season is %s", api.ErrConflict, c.status)
	}
	c.pause.Set(true)
	c.status = "paused"
	return nil
}

// Resume implements api.Arena.
func (c *Controller) Resume() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status != "paused" {
		return fmt.Errorf("%w: the season is %s", api.ErrConflict, c.status)
	}
	c.pause.Set(false)
	c.status = "running"
	return nil
}

// Stop implements api.Arena: the run ends with SeasonEnded{stopped}.
func (c *Controller) Stop() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status != "running" && c.status != "paused" {
		return fmt.Errorf("%w: the season is %s", api.ErrConflict, c.status)
	}
	c.status = "stopping"
	c.cancel()
	return nil
}
