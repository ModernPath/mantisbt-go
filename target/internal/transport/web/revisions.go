package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

type RevisionStore interface {
	ListIssueFieldRevisions(ctx context.Context, actor, issueID, fieldKey string, beforeVersion int64, limit int) ([]issues.FieldRevision, error)
	ListNoteRevisions(ctx context.Context, actor, issueID, noteID string, beforeVersion int64, limit int) ([]issues.NoteRevision, error)
}

func (s *Server) AttachRevisions(revisions RevisionStore) { s.revisions = revisions }

func (s *Server) handleRevisionRoute(w http.ResponseWriter, r *http.Request) bool {
	if s.revisions == nil || r.Method != http.MethodGet {
		return false
	}
	path := r.URL.EscapedPath()
	var rest string
	switch {
	case strings.HasPrefix(path, issueDetailPath) && strings.HasSuffix(path, "/revisions"):
		rest = strings.TrimSuffix(strings.TrimPrefix(path, issueDetailPath), "/revisions")
	case strings.HasPrefix(path, "/workspace/api/issues/") && strings.HasSuffix(path, "/revisions"):
		rest = strings.TrimSuffix(strings.TrimPrefix(path, "/workspace/api/issues/"), "/revisions")
	default:
		return false
	}
	actor, signedIn := s.sessions.Actor(requestSession(r))
	if !signedIn {
		http.Error(w, "Sign in required.", http.StatusUnauthorized)
		return true
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if idx := strings.Index(rest, "/notes/"); idx > 0 {
		issueID := rest[:idx]
		noteID := rest[idx+len("/notes/"):]
		list, err := s.revisions.ListNoteRevisions(r.Context(), actor, issueID, noteID, before, limit)
		if err != nil {
			if errors.Is(err, issues.ErrRevisionForbidden) {
				http.Error(w, "Forbidden.", http.StatusForbidden)
			} else {
				http.Error(w, "Issue unavailable.", http.StatusNotFound)
			}
			return true
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"revisions": list})
		return true
	}
	field := r.URL.Query().Get("field")
	if field == "" {
		field = "description"
	}
	list, err := s.revisions.ListIssueFieldRevisions(r.Context(), actor, rest, field, before, limit)
	if err != nil {
		if errors.Is(err, issues.ErrRevisionForbidden) {
			http.Error(w, "Forbidden.", http.StatusForbidden)
		} else {
			http.Error(w, "Issue unavailable.", http.StatusNotFound)
		}
		return true
	}
	writeWebJSON(w, http.StatusOK, map[string]any{"revisions": list})
	return true
}
