package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

const issueNotesSuffix = "/notes"

type IssueNotesReader interface {
	ReadIssueNotes(ctx context.Context, actorID, issueID string) ([]issues.Note, error)
}

func (s *Server) AttachRehearsalIssueNotes(reader IssueNotesReader) {
	s.issueNotes = reader
}

func issueNotesSegment(rawTarget string) (string, bool) {
	rawPath, _, _ := strings.Cut(rawTarget, "?")
	prefix, ok := strings.CutSuffix(rawPath, issueNotesSuffix)
	if !ok {
		return "", false
	}
	return issueDetailSegment(prefix)
}

func (s *Server) rehearsalIssueNotes(w http.ResponseWriter, r *http.Request, rawID string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if r.Method == http.MethodPost && s.noteCreate != nil {
		if !issues.ValidID(rawID) {
			writeIssueError(w, http.StatusNotFound, "issue_unavailable")
			return
		}
		s.createRehearsalIssueNote(w, r, actor, session, rawID)
		return
	}
	if r.Method != http.MethodGet || s.issueNotes == nil {
		allow := "GET"
		if s.issueNotes == nil {
			allow = "POST"
		} else if s.noteCreate != nil {
			allow = "GET, POST"
		}
		methodNotAllowed(w, allow)
		return
	}
	if !issues.ValidID(rawID) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	notes, err := s.issueNotes.ReadIssueNotes(r.Context(), actor, rawID)
	switch {
	case errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
	case err != nil:
		writeIssueError(w, http.StatusInternalServerError, "issue_read_failed")
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Notes []issues.Note `json:"notes"`
		}{Notes: notes})
	}
}
