package api

import (
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"
)

// Limits from docs/workspace.md.
const (
	MaxRequestText   = 4000
	MaxDraftTitle    = 80
	MaxDraftDesc     = 3000
	MaxCriterion     = 300
	MaxCriteria      = 20
	MaxDecisionText  = 1000
	MaxBugReportText = 4000
)

// Draft is a ticket draft (TicketDraftProposed.draft), as edited by the user.
type Draft struct {
	Title              string   `json:"title"`
	Description        string   `json:"description"`
	AcceptanceCriteria []string `json:"acceptance_criteria"`
	Difficulty         int      `json:"difficulty"`
	Bounty             int64    `json:"bounty"`
}

// Validate checks a draft.
func (d Draft) Validate() error {
	switch {
	case strings.TrimSpace(d.Title) == "" || utf8.RuneCountInString(d.Title) > MaxDraftTitle:
		return fmt.Errorf("title must be 1..%d characters", MaxDraftTitle)
	case strings.TrimSpace(d.Description) == "" || utf8.RuneCountInString(d.Description) > MaxDraftDesc:
		return fmt.Errorf("description must be 1..%d characters", MaxDraftDesc)
	case len(d.AcceptanceCriteria) > MaxCriteria:
		return fmt.Errorf("at most %d acceptance criteria", MaxCriteria)
	case d.Difficulty < 1 || d.Difficulty > 5:
		return fmt.Errorf("difficulty must be 1..5")
	case d.Bounty < 0:
		return fmt.Errorf("bounty must be >= 0 (0 means difficulty × base_rate)")
	}
	for _, c := range d.AcceptanceCriteria {
		if strings.TrimSpace(c) == "" || utf8.RuneCountInString(c) > MaxCriterion {
			return fmt.Errorf("each acceptance criterion must be 1..%d characters", MaxCriterion)
		}
	}
	return nil
}

// RequestReply is the answer to POST /api/requests.
type RequestReply struct {
	RequestID string `json:"request_id"`
	Draft     Draft  `json:"draft"`
}

type textBody struct {
	Text string `json:"text"`
}

func validText(w http.ResponseWriter, text string, max int) bool {
	if strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > max || !utf8.ValidString(text) {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("text must be 1..%d characters", max))
		return false
	}
	return true
}

func (s *Server) workspace(w http.ResponseWriter) (Workspace, bool) {
	if s.o.Workspace == nil {
		writeError(w, http.StatusConflict, "this endpoint needs Workspace mode")
		return nil, false
	}
	return s.o.Workspace, true
}

// Input is validated before the mode check, so a bad request is a 400 in
// every mode.

func (s *Server) postRequest(w http.ResponseWriter, r *http.Request) {
	var b textBody
	if !decodeBody(w, r, &b) || !validText(w, b.Text, MaxRequestText) {
		return
	}
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	reply, err := ws.Request(r.Context(), b.Text)
	if err != nil {
		actionError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, reply)
}

func (s *Server) postConfirm(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var b struct {
		Draft Draft `json:"draft"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	if err := b.Draft.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid draft: "+err.Error())
		return
	}
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	ticketID, err := ws.Confirm(r.Context(), id, b.Draft)
	if err != nil {
		actionError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"ticket_id": ticketID})
}

func (s *Server) postDecision(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var b struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	switch {
	case b.Decision != "accept" && b.Decision != "reject":
		writeError(w, http.StatusBadRequest, "decision must be accept or reject")
		return
	case b.Decision == "reject" && strings.TrimSpace(b.Reason) == "":
		writeError(w, http.StatusBadRequest, "a reason is required to reject")
		return
	case utf8.RuneCountInString(b.Reason) > MaxDecisionText:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("reason longer than %d characters", MaxDecisionText))
		return
	}
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	if err := ws.Decide(r.Context(), id, b.Decision, b.Reason); err != nil {
		actionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"attempt_id": id, "decision": b.Decision})
}

func (s *Server) postBug(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var b textBody
	if !decodeBody(w, r, &b) || !validText(w, b.Text, MaxBugReportText) {
		return
	}
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	if err := ws.ReportBug(r.Context(), id, b.Text); err != nil {
		actionError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"ticket_id": id})
}

func (s *Server) postClaimDecision(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var b struct {
		Decision string `json:"decision"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	if b.Decision != "valid" && b.Decision != "invalid" {
		writeError(w, http.StatusBadRequest, "decision must be valid or invalid")
		return
	}
	ws, ok := s.workspace(w)
	if !ok {
		return
	}
	if err := ws.DecideClaim(r.Context(), id, b.Decision == "valid"); err != nil {
		actionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"claim_id": id, "decision": b.Decision})
}
