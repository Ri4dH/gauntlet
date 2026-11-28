// Package api serves the REST API and the event WebSocket
// (docs/architecture.md, "API"). Every read is answered from projections
// folded from the event log; every write goes through a narrow interface
// (Arena controls, Workspace actions, export) and is validated here first.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"

	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
	"gauntlet/internal/proj"
)

// maxBody caps request bodies.
const maxBody = 64 << 10

// Source is the run the server shows: its event store, the projection that
// follows it, and (for diffs) its repository and run directory.
type Source struct {
	RunID   string
	Store   events.Store
	State   *proj.State
	Repo    *gitx.Repo // may be nil: diffs are then unavailable
	RunDir  string
	CapUSD  float64
	Arm     string                                                          // evolution | respawn | static
	Season  string                                                          // season name
	Control func() []ControlRun                                             // control runs of the same season and seed (may be nil)
	Replay  bool                                                            // a finished run served read-only
	Diff    func(ctx context.Context, a proj.Attempt) (string, bool, error) // overrides the git diff (tests)
}

// ControlRun is a control run's generation rows (GET /api/generations?include=control).
type ControlRun struct {
	RunID       string            `json:"run_id"`
	Arm         string            `json:"arm"`
	Generations []proj.Generation `json:"generations"`
}

// Arena runs and steers an Arena season (POST /api/season/*).
type Arena interface {
	Start(ctx context.Context) error
	Pause() error
	Resume() error
	Stop() error
	Status() string // idle | running | paused | stopping | ended
}

// ErrConflict is returned by Arena and Workspace methods when the action
// does not fit the current state (for example pausing a finished season).
var ErrConflict = errors.New("not possible in the current state")

// Workspace handles the Workspace-mode endpoints (build step 13).
type Workspace interface {
	Request(ctx context.Context, text string) (RequestReply, error)
	Confirm(ctx context.Context, requestID string, d Draft) (string, error)
	Decide(ctx context.Context, attemptID, decision, reason string) error
	ReportBug(ctx context.Context, ticketID, text string) error
	// DecideClaim settles a bug claim the author disputed: valid or not.
	DecideClaim(ctx context.Context, claimID string, valid bool) error
}

// Exporter renders genome exports (build step 14).
type Exporter interface {
	Export(ctx context.Context, genomeID, format string) (filename, contentType string, body []byte, err error)
}

// Options configures a Server.
type Options struct {
	// AuthToken, if set, is required as "Authorization: Bearer <token>" on
	// every request (on the WebSocket also accepted as ?access_token=).
	AuthToken string
	// AllowedHosts are the Host header values accepted when AuthToken is
	// empty (DNS-rebinding protection); localhost names are always allowed.
	AllowedHosts []string
	Arena        Arena
	Workspace    Workspace
	Exporter     Exporter
	// Families maps models to families (for the UI's colors).
	Families map[string]string
	Colors   map[string]string
	// Banner, if set, is a problem the user should see (Workspace: a
	// rebase conflict or the spent budget); shown by GET /api/state.
	Banner func() string
	// Static serves the UI (web.Handler); nil serves no UI. Its files are
	// served without the token; the host check still applies.
	Static http.Handler
}

// Server is the HTTP handler.
type Server struct {
	o   Options
	mux *http.ServeMux
	mu  sync.RWMutex
	src *Source
}

// New returns a server with no source loaded yet.
func New(o Options) *Server {
	s := &Server{o: o, mux: http.NewServeMux()}
	s.routes()
	return s
}

// SetSource switches the run the server shows.
func (s *Server) SetSource(src *Source) {
	s.mu.Lock()
	s.src = src
	s.mu.Unlock()
}

func (s *Server) source() *Source {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.src
}

func (s *Server) routes() {
	m := s.mux
	m.HandleFunc("GET /api/state", s.getState)
	m.HandleFunc("POST /api/season/{action}", s.postSeason)
	m.HandleFunc("GET /api/agents", s.getAgents)
	m.HandleFunc("GET /api/agents/{id}", s.getAgent)
	m.HandleFunc("GET /api/tickets", s.getTickets)
	m.HandleFunc("GET /api/tickets/{id}", s.getTicket)
	m.HandleFunc("GET /api/attempts/{id}", s.getAttempt)
	m.HandleFunc("GET /api/attempts/{id}/diff", s.getDiff)
	m.HandleFunc("GET /api/leaderboard", s.getLeaderboard)
	m.HandleFunc("GET /api/lineage", s.getLineage)
	m.HandleFunc("GET /api/generations", s.getGenerations)
	m.HandleFunc("POST /api/requests", s.postRequest)
	m.HandleFunc("POST /api/requests/{id}/confirm", s.postConfirm)
	m.HandleFunc("POST /api/attempts/{id}/decision", s.postDecision)
	m.HandleFunc("POST /api/tickets/{id}/bug", s.postBug)
	m.HandleFunc("POST /api/claims/{id}/decision", s.postClaimDecision)
	m.HandleFunc("GET /api/genomes/{id}/export", s.getExport)
	m.HandleFunc("GET /ws/events", s.wsEvents)
	m.HandleFunc("/api/", s.notFound)
	if s.o.Static != nil {
		m.Handle("/", s.o.Static)
	}
}

// notFound answers unrouted /api/ requests: 405 if the path exists with
// another method, otherwise 404.
func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	var allow []string
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		if m == r.Method {
			continue
		}
		probe := r.Clone(r.Context())
		probe.Method = m
		if _, pattern := s.mux.Handler(probe); pattern != "" && pattern != "/api/" {
			allow = append(allow, m)
		}
	}
	if len(allow) > 0 {
		w.Header().Set("Allow", strings.Join(allow, ", "))
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeError(w, http.StatusNotFound, "unknown endpoint")
}

// ServeHTTP implements http.Handler: host check, auth, then routing.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if s.o.AuthToken == "" && !s.hostAllowed(r.Host) {
		writeError(w, http.StatusForbidden, "host not allowed")
		return
	}
	if s.o.AuthToken != "" && !s.public(r) && !s.authorized(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="gauntlet"`)
		writeError(w, http.StatusUnauthorized, "missing or invalid bearer token")
		return
	}
	s.mux.ServeHTTP(w, r)
}

// public reports whether r is for the UI's static files, which carry no
// data and must load before the UI can attach the token (a browser cannot
// add a header to a page load). The API and the event stream are never public.
func (s *Server) public(r *http.Request) bool {
	if s.o.Static == nil {
		return false
	}
	_, pattern := s.mux.Handler(r)
	return pattern == "/"
}

func (s *Server) hostAllowed(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.Trim(h, "[]")
	switch h {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	for _, a := range s.o.AllowedHosts {
		if strings.EqualFold(a, h) || strings.EqualFold(a, host) {
			return true
		}
	}
	return false
}

func (s *Server) authorized(r *http.Request) bool {
	got := ""
	if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		got = strings.TrimSpace(v)
	} else if r.URL.Path == "/ws/events" {
		got = r.URL.Query().Get("access_token")
	}
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.o.AuthToken)) == 1
}

type errorBody struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorBody{Error: msg})
}

// decodeBody reads a JSON body strictly: application/json only (this also
// forces a CORS preflight, which the server never grants, so other sites
// cannot post to it), at most maxBody bytes, no unknown fields, one value.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	ct := r.Header.Get("Content-Type")
	if mt, _, _ := strings.Cut(ct, ";"); strings.TrimSpace(strings.ToLower(mt)) != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("body larger than %d bytes", maxBody))
		} else {
			writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		}
		return false
	}
	if dec.More() {
		writeError(w, http.StatusBadRequest, "invalid JSON body: more than one value")
		return false
	}
	return true
}

// actionError maps an Arena or Workspace error to a status.
func actionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// Errors an Arena, Workspace or Exporter may wrap.
var (
	ErrNotFound = errors.New("not found")
	ErrInvalid  = errors.New("invalid input")
)

// Source returns the run the server currently shows (nil if none).
func (s *Server) Source() *Source { return s.source() }
