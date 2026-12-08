package web

import (
	"context"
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

func parseRevisionQuery(r *http.Request) (before, revision int64, limit int, ok bool) {
	q := r.URL.Query()
	for _, vals := range q {
		if len(vals) > 1 {
			return 0, 0, 0, false
		}
	}
	_, hasBefore := q["before"]
	if raw := q.Get("before"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			return 0, 0, 0, false
		}
		before = v
	}
	if raw, hasRevision := q["revision"]; hasRevision {
		if hasBefore || len(raw) == 0 || raw[0] == "" {
			return 0, 0, 0, false
		}
		v, err := strconv.ParseInt(raw[0], 10, 64)
		if err != nil || v <= 0 {
			return 0, 0, 0, false
		}
		revision = v
	}
	limit = 25
	if raw := q.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return 0, 0, 0, false
		}
		if v > 25 {
			v = 25
		}
		limit = v
	}
	return before, revision, limit, true
}

func writeRevisionError(w http.ResponseWriter, _ error) {
	http.Error(w, "Issue unavailable.", http.StatusNotFound)
}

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
	before, revision, limit, ok := parseRevisionQuery(r)
	if !ok {
		http.Error(w, "Issue unavailable.", http.StatusNotFound)
		return true
	}
	if idx := strings.Index(rest, "/notes/"); idx > 0 {
		issueID := rest[:idx]
		noteID := rest[idx+len("/notes/"):]
		if revision > 0 {
			list, err := s.revisions.ListNoteRevisions(r.Context(), actor, issueID, noteID, revision+1, 1)
			if err != nil {
				writeRevisionError(w, err)
				return true
			}
			if len(list) == 0 || list[0].Version != revision {
				writeRevisionError(w, issues.ErrIssueUnavailable)
				return true
			}
			writeWebJSON(w, http.StatusOK, map[string]any{"revisions": list[:1], "has_older": false})
			return true
		}
		list, err := s.revisions.ListNoteRevisions(r.Context(), actor, issueID, noteID, before, limit+1)
		if err != nil {
			writeRevisionError(w, err)
			return true
		}
		hasOlder := len(list) > limit
		if hasOlder {
			list = list[:limit]
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"revisions": list, "has_older": hasOlder})
		return true
	}
	field := r.URL.Query().Get("field")
	if field == "" {
		overview := make(map[string]any, 3)
		for _, f := range []string{"description", "steps_to_reproduce", "additional_information"} {
			if revision > 0 {
				list, err := s.revisions.ListIssueFieldRevisions(r.Context(), actor, rest, f, revision+1, 1)
				if err != nil {
					writeRevisionError(w, err)
					return true
				}
				if len(list) > 0 && list[0].Version == revision {
					overview[f] = map[string]any{"revisions": list[:1], "has_older": false}
				}
				continue
			}
			list, err := s.revisions.ListIssueFieldRevisions(r.Context(), actor, rest, f, before, limit+1)
			if err != nil {
				writeRevisionError(w, err)
				return true
			}
			if len(list) == 0 {
				continue
			}
			hasOlder := len(list) > limit
			if hasOlder {
				list = list[:limit]
			}
			overview[f] = map[string]any{"revisions": list, "has_older": hasOlder}
		}
		if revision > 0 && len(overview) == 0 {
			writeRevisionError(w, issues.ErrIssueUnavailable)
			return true
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"fields": overview})
		return true
	}
	if revision > 0 {
		list, err := s.revisions.ListIssueFieldRevisions(r.Context(), actor, rest, field, revision+1, 1)
		if err != nil {
			writeRevisionError(w, err)
			return true
		}
		if len(list) == 0 || list[0].Version != revision {
			writeRevisionError(w, issues.ErrIssueUnavailable)
			return true
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"revisions": list[:1], "has_older": false})
		return true
	}
	list, err := s.revisions.ListIssueFieldRevisions(r.Context(), actor, rest, field, before, limit+1)
	if err != nil {
		writeRevisionError(w, err)
		return true
	}
	hasOlder := len(list) > limit
	if hasOlder {
		list = list[:limit]
	}
	writeWebJSON(w, http.StatusOK, map[string]any{"revisions": list, "has_older": hasOlder})
	return true
}
