package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"gauntlet/internal/proj"
)

// idRe validates IDs in paths (agents, tickets, attempts, genomes, requests).
var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

// pathID returns a validated path value, or writes 400.
func pathID(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	id := r.PathValue(name)
	if !idRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "invalid "+name)
		return "", false
	}
	return id, true
}

// loaded returns the current source, or writes 409 when no run is loaded.
func (s *Server) loaded(w http.ResponseWriter) (*Source, bool) {
	src := s.source()
	if src == nil || src.State == nil {
		writeError(w, http.StatusConflict, "no season is loaded")
		return nil, false
	}
	return src, true
}

// StateResponse is GET /api/state.
type StateResponse struct {
	Status       string            `json:"status"`
	Mode         string            `json:"mode"`
	RunID        string            `json:"run_id,omitempty"`
	Arm          string            `json:"arm,omitempty"`
	Season       *proj.Season      `json:"season"`
	Generation   int               `json:"generation"`
	Round        int               `json:"round"`
	SpendUSD     float64           `json:"spend_usd"`
	CapUSD       float64           `json:"cap_usd"`
	Families     map[string]string `json:"model_families"`
	FamilyColors map[string]string `json:"family_colors"`
	Banner       string            `json:"banner,omitempty"`
}

func (s *Server) status(src *Source) string {
	switch {
	case src != nil && src.Replay:
		return "replay"
	case s.o.Arena != nil:
		return s.o.Arena.Status()
	case src != nil && src.State != nil && src.State.Season().Ended:
		return "ended"
	case src != nil:
		return "running"
	}
	return "idle"
}

func (s *Server) getState(w http.ResponseWriter, r *http.Request) {
	src := s.source()
	resp := StateResponse{Status: s.status(src), Mode: "arena", Families: nonNil(s.o.Families), FamilyColors: nonNil(s.o.Colors)}
	if s.o.Workspace != nil {
		resp.Mode = "workspace"
	}
	if s.o.Banner != nil {
		resp.Banner = s.o.Banner()
	}
	if src != nil && src.State != nil {
		season := src.State.Season()
		resp.Season, resp.RunID, resp.Arm = &season, src.RunID, src.Arm
		resp.Generation, resp.Round, resp.SpendUSD, resp.CapUSD = season.Generation, season.Round, season.SpendUSD, src.CapUSD
		if season.Mode != "" {
			resp.Mode = season.Mode
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func (s *Server) postSeason(w http.ResponseWriter, r *http.Request) {
	if s.o.Arena == nil {
		writeError(w, http.StatusConflict, "season controls are not available (replay or workspace mode)")
		return
	}
	var err error
	switch r.PathValue("action") {
	case "start":
		err = s.o.Arena.Start(context.WithoutCancel(r.Context()))
	case "pause":
		err = s.o.Arena.Pause()
	case "resume":
		err = s.o.Arena.Resume()
	case "stop":
		err = s.o.Arena.Stop()
	default:
		writeError(w, http.StatusNotFound, "unknown season action (start, pause, resume, stop)")
		return
	}
	if err != nil {
		actionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": s.o.Arena.Status()})
}

// AgentOut is an agent with its model family.
type AgentOut struct {
	proj.Agent
	Family string `json:"family"`
}

func (s *Server) agentOut(a proj.Agent) AgentOut {
	f := s.o.Families[a.Model]
	if f == "" {
		f = "other"
	}
	return AgentOut{Agent: a, Family: f}
}

func (s *Server) getAgents(w http.ResponseWriter, r *http.Request) {
	src, ok := s.loaded(w)
	if !ok {
		return
	}
	out := []AgentOut{}
	for _, a := range src.State.Agents() {
		out = append(out, s.agentOut(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	src, ok := s.loaded(w)
	if !ok {
		return
	}
	a, found := src.State.Agent(id)
	if !found {
		writeError(w, http.StatusNotFound, "unknown agent")
		return
	}
	resp := map[string]any{"agent": s.agentOut(a)}
	if a.CurrentAttempt != "" {
		if at, ok := src.State.Attempt(a.CurrentAttempt); ok {
			resp["current_attempt"] = at
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) getTickets(w http.ResponseWriter, r *http.Request) {
	src, ok := s.loaded(w)
	if !ok {
		return
	}
	tickets := src.State.Tickets()
	columns := map[string][]string{}
	for _, t := range tickets {
		columns[t.State] = append(columns[t.State], t.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tickets": tickets, "columns": columns})
}

func (s *Server) getTicket(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	src, ok := s.loaded(w)
	if !ok {
		return
	}
	t, found := src.State.Ticket(id)
	if !found {
		writeError(w, http.StatusNotFound, "unknown ticket")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ticket": t, "attempts": src.State.Attempts(t.Attempts),
		"subcontracts": src.State.Subcontracts(t.Attempts)})
}

func (s *Server) getAttempt(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	src, ok := s.loaded(w)
	if !ok {
		return
	}
	a, found := src.State.Attempt(id)
	if !found {
		writeError(w, http.StatusNotFound, "unknown attempt")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"attempt": a, "subcontracts": src.State.Subcontracts([]string{id})})
}

// DiffResponse is GET /api/attempts/{id}/diff.
type DiffResponse struct {
	AttemptID  string `json:"attempt_id"`
	BaseCommit string `json:"base_commit,omitempty"`
	HeadCommit string `json:"head_commit,omitempty"`
	Live       bool   `json:"live"` // the uncommitted worktree of a running attempt
	Diff       string `json:"diff"`
}

func (s *Server) getDiff(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	src, ok := s.loaded(w)
	if !ok {
		return
	}
	a, found := src.State.Attempt(id)
	if !found {
		writeError(w, http.StatusNotFound, "unknown attempt")
		return
	}
	diff, live, err := s.diff(r.Context(), src, a)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "diff unavailable")
		return
	}
	writeJSON(w, http.StatusOK, DiffResponse{AttemptID: id, BaseCommit: a.BaseCommit, HeadCommit: a.HeadCommit, Live: live, Diff: diff})
}

// diff returns the live worktree diff of a running attempt, or the diff of
// its last submission.
func (s *Server) diff(ctx context.Context, src *Source, a proj.Attempt) (string, bool, error) {
	if src.Diff != nil {
		return src.Diff(ctx, a)
	}
	if src.Repo == nil || a.BaseCommit == "" {
		return "", false, nil
	}
	if !src.Replay && (a.State == proj.AttemptWorking || a.State == proj.AttemptSubmitted || a.State == proj.AttemptGating) && src.RunDir != "" {
		wt := filepath.Join(src.RunDir, "g"+strconv.Itoa(a.Generation), "worktrees", a.ID)
		if info, err := os.Stat(wt); err == nil && info.IsDir() {
			d, err := src.Repo.LiveDiff(ctx, wt, a.BaseCommit)
			return d, true, err
		}
	}
	if a.HeadCommit == "" {
		return "", false, nil
	}
	d, err := src.Repo.Diff(ctx, a.BaseCommit, a.HeadCommit)
	return d, false, err
}

func (s *Server) getLeaderboard(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	group, scope := q.Get("group"), q.Get("scope")
	if group == "" {
		group = "agent"
	}
	if scope == "" {
		scope = "generation"
	}
	if group != "agent" && group != "model" && group != "lineage" {
		writeError(w, http.StatusBadRequest, "group must be agent, model or lineage")
		return
	}
	if scope != "generation" && scope != "season" {
		writeError(w, http.StatusBadRequest, "scope must be generation or season")
		return
	}
	src, ok := s.loaded(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"group": group, "scope": scope, "rows": src.State.Leaderboard(group, scope)})
}

func (s *Server) getLineage(w http.ResponseWriter, r *http.Request) {
	src, ok := s.loaded(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, src.State.Lineage())
}

func (s *Server) getGenerations(w http.ResponseWriter, r *http.Request) {
	include := r.URL.Query().Get("include")
	if include != "" && include != "control" {
		writeError(w, http.StatusBadRequest, "include must be control")
		return
	}
	src, ok := s.loaded(w)
	if !ok {
		return
	}
	resp := map[string]any{"run_id": src.RunID, "arm": src.Arm, "generations": src.State.Generations()}
	if include == "control" {
		controls := []ControlRun{}
		if src.Control != nil {
			controls = append(controls, src.Control()...)
		}
		resp["controls"] = controls
	}
	writeJSON(w, http.StatusOK, resp)
}

var exportFormats = map[string]bool{"yaml": true, "claude-md": true, "agents-md": true, "skill": true}

func (s *Server) getExport(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	format := r.URL.Query().Get("format")
	if !exportFormats[format] {
		writeError(w, http.StatusBadRequest, "format must be yaml, claude-md, agents-md or skill")
		return
	}
	if s.o.Exporter == nil {
		writeError(w, http.StatusNotImplemented, "genome export is not available yet")
		return
	}
	name, ct, body, err := s.o.Exporter.Export(r.Context(), id, format)
	if err != nil {
		actionError(w, err)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(name)+`"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
