package api

import (
	"context"
	"errors"
	"net/http"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

type FilterSearchService interface {
	ListFilters(ctx context.Context, actorID, projectID string) ([]app.IntegrationNamedFilter, error)
	SearchFilter(ctx context.Context, actorID, projectID, filterID string, page, perPage int) ([]app.IntegrationIssueSummary, bool, error)
}

// AttachFilters registers the native saved-filter list and search routes (Epic 966).
func (s *Server) AttachFilters(search FilterSearchService) {
	if search == nil {
		return
	}
	s.Handle(http.MethodGet, "/api/v1/projects/{id}/filters", func(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
		s.listFilters(w, r, principal, search)
	})
	s.Handle(http.MethodGet, "/api/v1/projects/{id}/filters/{filterId}/issues", func(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
		s.searchFilterIssues(w, r, principal, search)
	})
}

func (s *Server) listFilters(w http.ResponseWriter, r *http.Request, principal identity.Principal, search FilterSearchService) {
	projectID := r.PathValue("id")
	if !s.Authorize(r.Context(), w, principal, identity.OperationIssueRead, projectID) {
		return
	}
	items, err := search.ListFilters(r.Context(), principal.Token.OwnerID, projectID)
	if err != nil {
		if errors.Is(err, projects.ErrUnavailable) {
			WriteError(w, r, http.StatusNotFound, "not_found", "Project not found.", nil)
			return
		}
		WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		return
	}
	if items == nil {
		items = []app.IntegrationNamedFilter{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) searchFilterIssues(w http.ResponseWriter, r *http.Request, principal identity.Principal, search FilterSearchService) {
	projectID := r.PathValue("id")
	if !s.Authorize(r.Context(), w, principal, identity.OperationIssueRead, projectID) {
		return
	}
	page, err := ParsePage(r)
	if err != nil {
		RefusePage(w, r, err) // SR-393 c:8218a5ee the refusal names the field in fields
		return
	}
	items, hasNext, err := search.SearchFilter(r.Context(), principal.Token.OwnerID, projectID, r.PathValue("filterId"), page.Number, page.PerPage)
	if err != nil {
		if errors.Is(err, projects.ErrUnavailable) || errors.Is(err, reporting.ErrFilterUnavailable) {
			WriteError(w, r, http.StatusNotFound, "not_found", "Filter not found.", nil)
			return
		}
		WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		return
	}
	WritePage(w, r, items, page, hasNext)
}
