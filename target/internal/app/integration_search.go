package app

import (
	"context"

	"mantisbtmodern.local/pilot/internal/issues"
	reportingstore "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

// IntegrationFilterOwner identifies the owner of a listed named filter.
type IntegrationFilterOwner struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

// IntegrationNamedFilter is the API-ready representation of a saved filter
// available to an integration client for a project (SR-390-0).
type IntegrationNamedFilter struct {
	ID     string                 `json:"id"`
	Name   string                 `json:"name"`
	Public bool                   `json:"public"`
	Owner  IntegrationFilterOwner `json:"owner"`
}

// IntegrationIssueSummary is the API-ready issue summary returned by a saved
// filter search (SR-394-0).
type IntegrationIssueSummary struct {
	ID      string              `json:"id"`
	Summary string              `json:"summary"`
	Status  string              `json:"status"`
	Project issues.IssueProject `json:"project"`
}

// IntegrationSearchStore provides snapshot-consistent filter discovery and
// saved-filter issue search for the native API.
type IntegrationSearchStore interface {
	ListIntegrationFilters(ctx context.Context, actorID, projectID string) ([]reportingstore.IntegrationNamedFilter, error)
	SearchIntegrationFilter(ctx context.Context, actorID, projectID, filterID string, page, perPage int) ([]reportingstore.IntegrationIssueSummary, bool, error)
}

// IntegrationSearch coordinates saved-filter discovery and issue search for
// integration endpoints without exposing repository types to transport.
type IntegrationSearch struct {
	store    IntegrationSearchStore
	profiles issues.ProfileReader
}

func NewIntegrationSearch(store IntegrationSearchStore, profiles issues.ProfileReader) *IntegrationSearch {
	return &IntegrationSearch{store: store, profiles: profiles}
}

func (s *IntegrationSearch) ListFilters(ctx context.Context, actorID, projectID string) ([]IntegrationNamedFilter, error) {
	rows, err := s.store.ListIntegrationFilters(ctx, actorID, projectID)
	if err != nil {
		return nil, err
	}
	items := make([]IntegrationNamedFilter, len(rows))
	for i, row := range rows {
		username := row.OwnerID
		if s.profiles != nil {
			if resolved, ok := s.profiles.Username(row.OwnerID); ok && resolved != "" {
				username = resolved
			}
		}
		items[i] = IntegrationNamedFilter{
			ID:     row.ID,
			Name:   row.Name,
			Public: row.Public,
			Owner: IntegrationFilterOwner{
				ID:       row.OwnerID,
				Username: username,
			},
		}
	}
	return items, nil
}

func (s *IntegrationSearch) SearchFilter(ctx context.Context, actorID, projectID, filterID string, page, perPage int) ([]IntegrationIssueSummary, bool, error) {
	rows, hasNext, err := s.store.SearchIntegrationFilter(ctx, actorID, projectID, filterID, page, perPage)
	if err != nil {
		return nil, false, err
	}
	items := make([]IntegrationIssueSummary, len(rows))
	for i, row := range rows {
		items[i] = IntegrationIssueSummary{
			ID:      row.ID,
			Summary: row.Summary,
			Status:  row.Status,
			Project: issues.IssueProject{
				ID:   row.ProjectID,
				Name: row.ProjectName,
			},
		}
	}
	return items, hasNext, nil
}
