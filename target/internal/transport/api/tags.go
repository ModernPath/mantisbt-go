package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
)

type TagService interface {
	ListAuthorizedTags(ctx context.Context, actor, query string) ([]issues.Tag, error)
	ListIssueTags(ctx context.Context, actor, issueID string) ([]issues.IssueTag, error)
	ReconcileIssueTags(ctx context.Context, actor, issueID string, names []string) ([]issues.IssueTag, error)
	ReadIssue(ctx context.Context, actor, issueID string) (issues.Details, error)
}

func (s *Server) AttachTags(tags TagService) {
	if tags == nil {
		return
	}
	s.Handle(http.MethodGet, "/api/v1/tags", func(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
		if len(principal.Token.Scope.Operations) > 0 && !slices.Contains(principal.Token.Scope.Operations, identity.OperationIssueRead) {
			insufficientScope(w)
			return
		}
		list, err := tags.ListAuthorizedTags(r.Context(), principal.Token.OwnerID, r.URL.Query().Get("q"))
		if err != nil {
			if errors.Is(err, issues.ErrTagForbidden) {
				WriteError(w, r, http.StatusForbidden, "insufficient_scope", "Forbidden.", nil)
				return
			}
			WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
			return
		}
		if list == nil {
			list = []issues.Tag{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"tags": list})
	})
	s.Handle(http.MethodGet, "/api/v1/issues/{id}/tags", func(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
		id := r.PathValue("id")
		details, err := tags.ReadIssue(r.Context(), principal.Token.OwnerID, id)
		if err != nil {
			WriteError(w, r, http.StatusNotFound, "not_found", "Issue not found.", nil)
			return
		}
		if !s.Authorize(r.Context(), w, principal, identity.OperationIssueRead, details.Project.ID) {
			return
		}
		list, err := tags.ListIssueTags(r.Context(), principal.Token.OwnerID, id)
		if err != nil {
			if errors.Is(err, issues.ErrTagForbidden) {
				WriteError(w, r, http.StatusForbidden, "insufficient_scope", "Forbidden.", nil)
				return
			}
			WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
			return
		}
		if list == nil {
			list = []issues.IssueTag{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"tags": list})
	})
	s.Handle(http.MethodPut, "/api/v1/issues/{id}/tags", func(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
		id := r.PathValue("id")
		details, err := tags.ReadIssue(r.Context(), principal.Token.OwnerID, id)
		if err != nil {
			WriteError(w, r, http.StatusNotFound, "not_found", "Issue not found.", nil)
			return
		}
		if !s.Authorize(r.Context(), w, principal, identity.OperationIssueRead, details.Project.ID) ||
			!s.Authorize(r.Context(), w, principal, identity.OperationIssueReport, details.Project.ID) {
			return
		}
		var body struct {
			Tags []string `json:"tags"`
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxNativeBytes+1))
		if err != nil || len(raw) > maxNativeBytes || json.Unmarshal(raw, &body) != nil || body.Tags == nil {
			WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid tag set.", nil)
			return
		}
		updated, err := tags.ReconcileIssueTags(r.Context(), principal.Token.OwnerID, id, body.Tags)
		if err != nil {
			switch {
			case errors.Is(err, issues.ErrInvalidTagName), errors.Is(err, issues.ErrTagRetired), errors.Is(err, issues.ErrTagNotFound):
				WriteError(w, r, http.StatusUnprocessableEntity, "validation_failed", "Invalid tag.", nil)
			case errors.Is(err, issues.ErrIssueUnavailable):
				WriteError(w, r, http.StatusNotFound, "not_found", "Issue not found.", nil)
			case errors.Is(err, issues.ErrTagForbidden):
				WriteError(w, r, http.StatusForbidden, "insufficient_scope", "Forbidden.", nil)
			default:
				WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
			}
			return
		}
		if updated == nil {
			updated = []issues.IssueTag{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"tags": updated})
	})
}
