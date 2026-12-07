package postgres

import (
	"context"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/projects"
)

// SR-327-0: use the existing project gate and the verified actor's effective owning-project role.
func (r *Reader) ReadAccess(ctx context.Context, query projects.Query, actor, projectID string) ([]projects.IssueReadAccess, error) {
	if actor == "" || (projectID != "" && !id.IsCanonical(projectID)) {
		return nil, nil
	}
	rows, err := query.Query(ctx, `
		SELECT p.id::text, p.name, COALESCE(m.role_level, a.role_level),
			policy.project_id IS NOT NULL, policy.read_threshold, policy.private_threshold,
			policy.limited_threshold, policy.limited_mode
		FROM projects p
		LEFT JOIN project_members m ON m.project_id=p.id AND m.actor_id=$1
		LEFT JOIN project_actor_roles a ON a.actor_id=$1
		LEFT JOIN project_issue_read_policies policy ON policy.project_id=p.id
		WHERE `+visible+` AND (NULLIF($2, '')::uuid IS NULL OR p.id=NULLIF($2, '')::uuid)`, actor, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var allowed []projects.IssueReadAccess
	for rows.Next() {
		var access projects.IssueReadAccess
		var role, read, private, limited *int16
		var mode *string
		var configured bool
		if err := rows.Scan(&access.Project.ID, &access.Project.Name, &role, &configured, &read, &private, &limited, &mode); err != nil {
			return nil, err
		}
		if role != nil && projects.Role(*role).Valid() {
			value := projects.Role(*role)
			access.Role = &value
		}
		if configured {
			if access.Role == nil || read == nil || private == nil || limited == nil || mode == nil {
				continue
			}
			policy := projects.IssueReadPolicy{Read: *read, Private: *private, Limited: *limited, Mode: projects.LimitedViewMode(*mode)}
			if !policy.Valid() || *role < policy.Read {
				continue
			}
			access.Policy = &policy
		}
		allowed = append(allowed, access)
	}
	return allowed, rows.Err()
}

// CategoryName uses the owning project's current historical label even when reporting is disabled.
func (r *Reader) CategoryName(ctx context.Context, query projects.Query, projectID, categoryID string) (string, error) {
	var name string
	err := query.QueryRow(ctx, `SELECT name FROM project_categories
		WHERE project_id=$1::uuid AND id=$2::uuid`, projectID, categoryID).Scan(&name)
	return name, err
}
