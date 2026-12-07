package postgres

import (
	"context"
	"errors"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/projects"
)

var errMissingDefaults = errors.New("reporting project has no configured initial state")

// SR-326-0: read current authorization, configuration and eligibility in one statement.
func (r *Reader) ReportOptions(ctx context.Context, actor, projectID string) (projects.ReportOptions, error) {
	return ReportOptionsIn(ctx, r.pool, actor, projectID)
}

// ReportOptionsIn applies the Projects eligibility rules inside a caller-owned transaction.
func ReportOptionsIn(ctx context.Context, query projects.Query, actor, projectID string) (projects.ReportOptions, error) {
	if actor == "" || !id.IsCanonical(projectID) {
		return projects.ReportOptions{}, projects.ErrUnavailable
	}
	rows, err := query.Query(ctx, `
		SELECT p.id::text, p.name, p.initial_status, p.initial_resolution, p.initial_visibility, c.id::text, c.name
		FROM projects p
		LEFT JOIN project_categories c ON c.project_id=p.id AND c.enabled AND c.default_handler_id IS NULL
		WHERE `+visible+` AND p.id=$2::uuid ORDER BY c.name COLLATE "C", c.id`, actor, projectID)
	if err != nil {
		return projects.ReportOptions{}, err
	}
	defer rows.Close()
	result := projects.ReportOptions{Categories: []projects.Category{}}
	for rows.Next() {
		var status, resolution, visibility, categoryID, categoryName *string
		if err := rows.Scan(&result.Project.ID, &result.Project.Name, &status, &resolution, &visibility, &categoryID, &categoryName); err != nil {
			return projects.ReportOptions{}, err
		}
		if status == nil || resolution == nil || visibility == nil {
			return projects.ReportOptions{}, errMissingDefaults
		}
		result.Initial = projects.InitialState{Status: *status, Resolution: *resolution, Visibility: *visibility}
		if categoryID != nil {
			result.Categories = append(result.Categories, projects.Category{ID: *categoryID, Name: *categoryName})
		}
	}
	if err := rows.Err(); err != nil {
		return projects.ReportOptions{}, err
	}
	if result.Project.ID == "" {
		return projects.ReportOptions{}, projects.ErrUnavailable
	}
	return result, nil
}
