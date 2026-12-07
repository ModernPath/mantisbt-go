// Package legacy reads a legacy MantisBT PostgreSQL database at schema
// version 215 into a staging bundle. Epic 974, SR-378.
package legacy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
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

// Extract reads one repeatable-read, read-only snapshot and writes a bundle.
// SR-378 c:3fabb269
func Extract(ctx context.Context, conn *pgx.Conn, options Options) (migration.Bundle, error) {
	if options.SourceInstance == "" || len(options.Projects) == 0 || options.Out == "" {
		return migration.Bundle{}, fmt.Errorf("%w: a source instance, projects and an output directory are required", ErrRefused)
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return migration.Bundle{}, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `SET LOCAL TIME ZONE 'UTC'; SET LOCAL client_encoding TO 'UTF8'`); err != nil {
		return migration.Bundle{}, err
	}
	var snapshot migration.Snapshot
	var readOnly string
	if err := tx.QueryRow(ctx, `SELECT current_setting('transaction_isolation'), current_setting('transaction_read_only'),
		current_setting('TimeZone'), current_setting('client_encoding')`).Scan(&snapshot.Isolation, &readOnly, &snapshot.TimeZone, &snapshot.ClientEncoding); err != nil {
		return migration.Bundle{}, err
	}
	snapshot.ReadOnly = readOnly == "on"
	if snapshot.Isolation != "repeatable read" || !snapshot.ReadOnly || snapshot.TimeZone != "UTC" || snapshot.ClientEncoding != "UTF8" {
		return migration.Bundle{}, fmt.Errorf("%w: the extraction transaction is not a read-only UTC UTF-8 snapshot", ErrRefused)
	}
	var version string
	err = tx.QueryRow(ctx, `SELECT value FROM mantis_config_table WHERE config_id = 'database_version' AND project_id = 0 AND user_id = 0`).Scan(&version)
	if err != nil || version != strconv.Itoa(migration.LegacySchemaVersion) {
		return migration.Bundle{}, fmt.Errorf("%w: legacy database_version must be %d", ErrRefused, migration.LegacySchemaVersion)
	}
	var writable []string
	for _, table := range tablesRead {
		var canWrite bool
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.has_table_privilege($1::regclass, 'INSERT, UPDATE, DELETE, TRUNCATE')
			OR pg_catalog.has_any_column_privilege($1::regclass, 'INSERT, UPDATE')`, table).Scan(&canWrite); err != nil {
			return migration.Bundle{}, fmt.Errorf("%w: unable to check privileges on %s", ErrRefused, table)
		}
		if canWrite {
			writable = append(writable, table)
		}
	}
	if len(writable) > 0 {
		return migration.Bundle{}, fmt.Errorf("%w: the extraction role can write %v", ErrRefused, writable)
	}
	selected := append([]int64(nil), options.Projects...)
	sort.Slice(selected, func(i, j int) bool { return selected[i] < selected[j] })
	var found int
	if err := tx.QueryRow(ctx, `SELECT count(DISTINCT id) FROM mantis_project_table WHERE id = ANY($1)`, selected).Scan(&found); err != nil {
		return migration.Bundle{}, err
	}
	if found != len(uniq(selected)) {
		return migration.Bundle{}, fmt.Errorf("%w: a selected project does not exist in the source", ErrRefused)
	}
	// The selection is closed over parent links: each ancestor of a selected
	// project is read with it, so legacy category inheritance can be followed.
	var projects []int64
	rows, err := tx.Query(ctx, `WITH RECURSIVE scope(id) AS (
			SELECT unnest($1::integer[])
			UNION SELECT h.parent_id FROM mantis_project_hierarchy_table h JOIN scope ON h.child_id = scope.id
		) SELECT p.id FROM mantis_project_table p WHERE p.id IN (SELECT id FROM scope) ORDER BY p.id`, selected)
	if err != nil {
		return migration.Bundle{}, err
	}
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return migration.Bundle{}, err
		}
		projects = append(projects, int64(id))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return migration.Bundle{}, err
	}

	staged := map[string][]migration.Row{}
	files := map[string][]byte{}
	manifest := migration.Manifest{
		SourceInstance: options.SourceInstance, LegacySchemaVersion: migration.LegacySchemaVersion,
		ToolVersion: migration.ToolVersion, TransformVersion: migration.TransformVersion,
		Projects: selected, Snapshot: snapshot,
	}
	actorIDs := map[int64]bool{}
	for _, query := range groupQueries {
		result, err := readRows(ctx, tx, query.sql, projects)
		if err != nil {
			return migration.Bundle{}, fmt.Errorf("read %s: %w", query.group, err)
		}
		for _, row := range result {
			for _, field := range []string{"user_id", "reporter_id", "handler_id"} {
				if id, err := row.Int(field); err == nil && id > 0 {
					actorIDs[id] = true
				}
			}
			if query.group == migration.GroupAttachments {
				// SR-378 c:3cfa80c6 database-stored bytes go to the bundle.
				content, _ := row["content"].([]byte)
				delete(row, "content")
				sourceKey, _ := migration.SourceKey(migration.GroupAttachments, row)
				size, _ := row.Int("filesize")
				if len(content) == 0 && size > 0 {
					manifest.Exceptions = append(manifest.Exceptions, migration.ManifestException{
						Group: migration.GroupAttachments, Key: sourceKey, Reason: migration.ReasonOutsideDatabase})
				} else {
					issue, _ := row.Int("bug_id")
					note, _ := row.Int("bugnote_id")
					noteKey := ""
					if note > 0 {
						noteKey = strconv.FormatInt(note, 10)
					}
					sum := sha256.Sum256(content)
					manifest.Attachments = append(manifest.Attachments, migration.ManifestAttachment{
						Key: sourceKey, IssueKey: strconv.FormatInt(issue, 10), NoteKey: noteKey,
						Filename: row.Text("filename"), MediaType: row.Text("file_type"),
						Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:]),
					})
					files[sourceKey] = content
				}
			}
		}
		staged[query.group] = result
		if options.AfterGroup != nil {
			if err := options.AfterGroup(query.group); err != nil {
				return migration.Bundle{}, err
			}
		}
	}
	ids := make([]int64, 0, len(actorIDs))
	for id := range actorIDs {
		ids = append(ids, id)
	}
	actors, err := readRows(ctx, tx, actorQuery, ids)
	if err != nil {
		return migration.Bundle{}, fmt.Errorf("read actors: %w", err)
	}
	staged[migration.GroupActors] = actors
	if err := tx.Commit(ctx); err != nil {
		return migration.Bundle{}, err
	}
	sort.Slice(manifest.Attachments, func(i, j int) bool { return manifest.Attachments[i].Key < manifest.Attachments[j].Key })
	sort.Slice(manifest.Exceptions, func(i, j int) bool { return manifest.Exceptions[i].Key < manifest.Exceptions[j].Key })
	return migration.WriteBundle(options.Out, manifest, staged, files, options.Now().UTC().Format(time.RFC3339))
}

func uniq(values []int64) []int64 {
	var result []int64
	for i, value := range values {
		if i == 0 || values[i-1] != value {
			result = append(result, value)
		}
	}
	return result
}

// readRows projects each row as source values: integers, text and booleans.
func readRows(ctx context.Context, tx pgx.Tx, sql string, argument []int64) ([]migration.Row, error) {
	rows, err := tx.Query(ctx, sql, argument)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []migration.Row
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return nil, err
		}
		row := migration.Row{}
		for i, field := range rows.FieldDescriptions() {
			switch value := values[i].(type) {
			case int16:
				row[field.Name] = int64(value)
			case int32:
				row[field.Name] = int64(value)
			case int64, string, bool, nil, []byte:
				row[field.Name] = value
			default:
				return nil, fmt.Errorf("unsupported legacy value in %s", field.Name)
			}
		}
		result = append(result, row)
	}
	return result, rows.Err()
}
