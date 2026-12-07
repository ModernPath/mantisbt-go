// Package legacy reads a legacy MantisBT PostgreSQL database at schema
// version 215 into a staging bundle. Epic 974, SR-378.
package legacy

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/migration"
)

// Options select what one extraction reads.
type Options struct {
	SourceInstance string
	Projects       []int64
	Out            string
	Now            func() time.Time
	// AfterGroup runs after each group is read inside the snapshot.
	AfterGroup func(group string) error
}

// ErrRefused marks an extraction that wrote no bundle.
var ErrRefused = errors.New("extraction refused")

// tablesRead are every legacy table extraction reads.
var tablesRead = []string{
	"mantis_config_table", "mantis_user_table", "mantis_project_table", "mantis_project_hierarchy_table",
	"mantis_project_user_list_table", "mantis_category_table", "mantis_bug_table", "mantis_bug_text_table",
	"mantis_bugnote_table", "mantis_bugnote_text_table", "mantis_bug_history_table",
	"mantis_bug_relationship_table", "mantis_bug_monitor_table", "mantis_bug_file_table",
}

const issueScope = `(SELECT id FROM mantis_bug_table WHERE project_id = ANY($1))`

var groupQueries = []struct{ group, sql string }{
	{migration.GroupProjects, `SELECT id, name, enabled, status, view_state, description, inherit_global
		FROM mantis_project_table WHERE id = ANY($1) ORDER BY id`},
	{migration.GroupHierarchy, `SELECT parent_id, child_id, inherit_parent
		FROM mantis_project_hierarchy_table WHERE child_id = ANY($1) ORDER BY parent_id, child_id`},
	{migration.GroupCategories, `SELECT id, project_id, user_id, name, status FROM mantis_category_table
		WHERE project_id = ANY($1) OR project_id = 0
			OR id IN (SELECT category_id FROM mantis_bug_table WHERE project_id = ANY($1)) ORDER BY id`},
	{migration.GroupMemberships, `SELECT project_id, user_id, access_level
		FROM mantis_project_user_list_table WHERE project_id = ANY($1) ORDER BY project_id, user_id`},
	{migration.GroupIssues, `SELECT b.id, b.project_id, b.reporter_id, b.handler_id, b.category_id, b.summary,
			b.status, b.resolution, b.view_state, b.severity, b.priority, b.reproducibility, b.projection,
			b.date_submitted, b.last_updated, b.build, b.version, b.fixed_in_version, b.target_version,
			b.platform, b.os, b.os_build, b.sticky, b.bug_text_id,
			t.description, t.steps_to_reproduce, t.additional_information
		FROM mantis_bug_table b LEFT JOIN mantis_bug_text_table t ON t.id = b.bug_text_id
		WHERE b.project_id = ANY($1) ORDER BY b.id`},
	{migration.GroupHistory, `SELECT id, user_id, bug_id, field_name, old_value, new_value, type, date_modified
		FROM mantis_bug_history_table WHERE bug_id IN ` + issueScope + ` ORDER BY id`},
	{migration.GroupNotes, `SELECT n.id, n.bug_id, n.reporter_id, n.view_state, n.date_submitted, n.last_modified,
			n.bugnote_text_id, t.note
		FROM mantis_bugnote_table n LEFT JOIN mantis_bugnote_text_table t ON t.id = n.bugnote_text_id
		WHERE n.bug_id IN ` + issueScope + ` ORDER BY n.id`},
	{migration.GroupRelationships, `SELECT id, source_bug_id, destination_bug_id, relationship_type
		FROM mantis_bug_relationship_table
		WHERE source_bug_id IN ` + issueScope + ` OR destination_bug_id IN ` + issueScope + ` ORDER BY id`},
	{migration.GroupMonitors, `SELECT bug_id, user_id FROM mantis_bug_monitor_table
		WHERE bug_id IN ` + issueScope + ` ORDER BY bug_id, user_id`},
	{migration.GroupAttachments, `SELECT id, bug_id, COALESCE(bugnote_id, 0) AS bugnote_id, user_id, filename,
			filesize, file_type, date_added, content
		FROM mantis_bug_file_table WHERE bug_id IN ` + issueScope + ` ORDER BY id`},
}

// actorColumns are the user columns that reach the bundle: no email,
// password, cookie string or API token. SR-378 c:2c0d01d8
const actorQuery = `SELECT id, username, enabled, access_level FROM mantis_user_table WHERE id = ANY($1) ORDER BY id`

// Extract is a stub.
func Extract(ctx context.Context, conn *pgx.Conn, options Options) (migration.Bundle, error) {
	return migration.Bundle{}, migration.ErrNotImplemented
}
