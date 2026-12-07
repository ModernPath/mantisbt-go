package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

const issueDetailPath = "/workspace/api/issues/"

type IssueDetailsReader interface {
	GetIssue(ctx context.Context, actorID, issueID string) (issues.Details, error)
}

func (s *Server) AttachIssueRead(reader IssueDetailsReader) {
	s.issueDetails = reader
}

func issueDetailSegment(rawTarget string) (string, bool) {
	rawPath, _, _ := strings.Cut(rawTarget, "?")
	rawID, ok := strings.CutPrefix(rawPath, issueDetailPath)
	return rawID, ok && rawID != "" && !strings.Contains(rawID, "/")
}

// SR-327-0: match the raw request target and authenticate before validating an identifier.
func (s *Server) issueDetail(w http.ResponseWriter, r *http.Request, rawID string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if r.Method == http.MethodPatch {
		s.patchIssue(w, r, rawID, actor, session)
		return
	}
	if r.Method != http.MethodGet {
		if s.issueEdit != nil {
			methodNotAllowed(w, "GET, PATCH")
			return
		}
		methodNotAllowed(w, "GET")
		return
	}
	if s.issueDetails == nil || !issues.ValidID(rawID) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	detail, err := s.issueDetails.GetIssue(r.Context(), actor, rawID)
	switch {
	case errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
	case err != nil:
		writeIssueError(w, http.StatusInternalServerError, "issue_read_failed")
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(detail)
	}
}

func writeIssueError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error string `json:"error"`
	}{Error: code})
}
