package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

type TagStore interface {
	ListAuthorizedTags(ctx context.Context, actor, query string) ([]issues.Tag, error)
	ListIssueTags(ctx context.Context, actor, issueID string) ([]issues.IssueTag, error)
	CreateTag(ctx context.Context, actor, name, description string) (issues.Tag, error)
	UpdateTag(ctx context.Context, actor, tagID, name, description string) (issues.Tag, error)
	RetireTag(ctx context.Context, actor, tagID string) error
	AttachIssueTags(ctx context.Context, actor, issueID string, names []string) ([]issues.IssueTag, error)
	DetachIssueTag(ctx context.Context, actor, issueID, tagID string) error
}

func (s *Server) AttachTags(tags TagStore) { s.tags = tags }

func (s *Server) handleTagsRoute(w http.ResponseWriter, r *http.Request) bool {
	if s.tags == nil {
		return false
	}
	path := r.URL.EscapedPath()
	if path == "/workspace/tags" {
		actor, signedIn := s.sessions.Actor(requestSession(r))
		if !signedIn {
			http.Error(w, "Sign in required.", http.StatusUnauthorized)
			return true
		}
		if r.Method == http.MethodGet {
			list, err := s.tags.ListAuthorizedTags(r.Context(), actor, r.URL.Query().Get("q"))
			if err != nil {
				writeTagWebError(w, err)
				return true
			}
			if list == nil {
				list = []issues.Tag{}
			}
			writeWebJSON(w, http.StatusOK, map[string]any{"tags": list})
			return true
		}
		if r.Method == http.MethodPost {
			if !s.allowMutation(w, actor) {
				return true
			}
			if r.Header.Get("Origin") != s.origin {
				http.Error(w, "Invalid origin.", http.StatusForbidden)
				return true
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			var body struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				http.Error(w, "Invalid tag.", http.StatusBadRequest)
				return true
			}
			tag, err := s.tags.CreateTag(r.Context(), actor, body.Name, body.Description)
			if err != nil {
				writeTagWebError(w, err)
				return true
			}
			writeWebJSON(w, http.StatusCreated, tag)
			return true
		}
		return false
	}
	if strings.HasPrefix(path, "/workspace/tags/") && r.Method == http.MethodPatch {
		actor, signedIn := s.sessions.Actor(requestSession(r))
		if !signedIn {
			http.Error(w, "Sign in required.", http.StatusUnauthorized)
			return true
		}
		if !s.allowMutation(w, actor) {
			return true
		}
		if r.Header.Get("Origin") != s.origin {
			http.Error(w, "Invalid origin.", http.StatusForbidden)
			return true
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		tagID := strings.TrimPrefix(path, "/workspace/tags/")
		var body struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "Invalid tag.", http.StatusBadRequest)
			return true
		}
		tag, err := s.tags.UpdateTag(r.Context(), actor, tagID, body.Name, body.Description)
		if err != nil {
			writeTagWebError(w, err)
			return true
		}
		writeWebJSON(w, http.StatusOK, tag)
		return true
	}
	if strings.HasPrefix(path, "/workspace/tags/") && strings.HasSuffix(path, "/retire") && r.Method == http.MethodPost {
		actor, signedIn := s.sessions.Actor(requestSession(r))
		if !signedIn {
			http.Error(w, "Sign in required.", http.StatusUnauthorized)
			return true
		}
		if !s.allowMutation(w, actor) {
			return true
		}
		if r.Header.Get("Origin") != s.origin {
			http.Error(w, "Invalid origin.", http.StatusForbidden)
			return true
		}
		tagID := strings.TrimSuffix(strings.TrimPrefix(path, "/workspace/tags/"), "/retire")
		if err := s.tags.RetireTag(r.Context(), actor, tagID); err != nil {
			writeTagWebError(w, err)
			return true
		}
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	if strings.HasPrefix(path, issueDetailPath) {
		rest := strings.TrimPrefix(path, issueDetailPath)
		if issueID, ok := strings.CutSuffix(rest, "/tags"); ok && issueID != "" && !strings.Contains(issueID, "/") {
			actor, signedIn := s.sessions.Actor(requestSession(r))
			if !signedIn {
				http.Error(w, "Sign in required.", http.StatusUnauthorized)
				return true
			}
			if r.Method == http.MethodGet {
				list, err := s.tags.ListIssueTags(r.Context(), actor, issueID)
				if err != nil {
					writeTagWebError(w, err)
					return true
				}
				if list == nil {
					list = []issues.IssueTag{}
				}
				writeWebJSON(w, http.StatusOK, map[string]any{"tags": list})
				return true
			}
			if r.Method == http.MethodPost {
				if !s.allowMutation(w, actor) {
					return true
				}
				if r.Header.Get("Origin") != s.origin {
					http.Error(w, "Invalid origin.", http.StatusForbidden)
					return true
				}
				r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
				var body struct {
					Names []string `json:"names"`
				}
				if json.NewDecoder(r.Body).Decode(&body) != nil {
					http.Error(w, "Invalid tag.", http.StatusBadRequest)
					return true
				}
				list, err := s.tags.AttachIssueTags(r.Context(), actor, issueID, body.Names)
				if err != nil {
					writeTagWebError(w, err)
					return true
				}
				writeWebJSON(w, http.StatusOK, map[string]any{"tags": list})
				return true
			}
			return false
		}
		if idx := strings.Index(rest, "/tags/"); idx > 0 && r.Method == http.MethodDelete {
			issueID := rest[:idx]
			tagID := rest[idx+len("/tags/"):]
			if tagID != "" && !strings.Contains(tagID, "/") {
				actor, signedIn := s.sessions.Actor(requestSession(r))
				if !signedIn {
					http.Error(w, "Sign in required.", http.StatusUnauthorized)
					return true
				}
				if !s.allowMutation(w, actor) {
					return true
				}
				if r.Header.Get("Origin") != s.origin {
					http.Error(w, "Invalid origin.", http.StatusForbidden)
					return true
				}
				if err := s.tags.DetachIssueTag(r.Context(), actor, issueID, tagID); err != nil {
					writeTagWebError(w, err)
					return true
				}
				w.WriteHeader(http.StatusNoContent)
				return true
			}
		}
	}
	return false
}

func writeWebJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeTagWebError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, issues.ErrInvalidTagName), errors.Is(err, issues.ErrTagRetired):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, issues.ErrTagDuplicate):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, issues.ErrTagForbidden):
		http.Error(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, issues.ErrIssueUnavailable):
		http.Error(w, "Issue unavailable.", http.StatusNotFound)
	case errors.Is(err, issues.ErrTagNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	default:
		http.Error(w, "Tag service unavailable.", http.StatusServiceUnavailable)
	}
}
