package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

func (r *IssueReader) readFormattingPolicyTx(ctx context.Context, tx pgx.Tx, projectID string) (issues.FormattingProfile, error) {
	prof := issues.DefaultFormattingProfile()
	err := tx.QueryRow(ctx, `SELECT format_profile, markdown_enabled, autolink_urls, autolink_issues, date_format, revision_view_threshold
		FROM project_formatting_policies WHERE project_id=$1::uuid`, projectID).Scan(
		&prof.FormatProfile, &prof.MarkdownEnabled, &prof.AutolinkURLs, &prof.AutolinkIssues, &prof.DateFormat, &prof.RevisionViewThreshold)
	if errors.Is(err, pgx.ErrNoRows) {
		return prof, nil
	}
	return prof, err
}

func (r *IssueReader) ReadProjectFormatting(ctx context.Context, actor, projectID string) (issues.FormattingProfile, error) {
	if actor == "" || !issues.ValidID(projectID) {
		return issues.FormattingProfile{}, issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.FormattingProfile{}, err
	}
	defer tx.Rollback(ctx)
	access, err := r.projects.ReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return issues.FormattingProfile{}, err
	}
	hasAccess := false
	for _, entry := range access {
		if entry.Project.ID == projectID && entry.Role != nil && entry.Role.Valid() {
			hasAccess = true
			break
		}
	}
	if !hasAccess {
		return issues.FormattingProfile{}, issues.ErrIssueUnavailable
	}
	prof, err := r.readFormattingPolicyTx(ctx, tx, projectID)
	if err != nil {
		return issues.FormattingProfile{}, err
	}
	return prof, tx.Commit(ctx)
}

func (r *IssueReader) ListIssueFieldRevisions(ctx context.Context, actor, issueID, fieldKey string, beforeVersion int64, limit int) ([]issues.FieldRevision, error) {
	if actor == "" || !issues.ValidID(issueID) {
		return nil, issues.ErrIssueUnavailable
	}
	switch fieldKey {
	case "description", "steps_to_reproduce", "additional_information":
	default:
		return nil, issues.ErrIssueUnavailable
	}
	if limit <= 0 || limit > 25 {
		limit = 25
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return nil, err
	}
	var projectID, reporterID string
	var role *projects.Role
	if err := tx.QueryRow(ctx, cte+` SELECT project_id::text, reporter_id, read_role FROM authorized_issues WHERE id=$4::uuid`,
		append(args, issueID)...).Scan(&projectID, &reporterID, &role); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, issues.ErrIssueUnavailable
		}
		return nil, err
	}
	prof, err := r.readFormattingPolicyTx(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	if actor != reporterID && (role == nil || *role < prof.RevisionViewThreshold) {
		return nil, issues.ErrRevisionForbidden
	}
	rows, err := tx.Query(ctx, `SELECT version, body, actor_id, occurred_at, provenance
		FROM read_issue_field_revisions($1::uuid, $2, $3, $4)`, issueID, fieldKey, beforeVersion, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []issues.FieldRevision{}
	for rows.Next() {
		var rev issues.FieldRevision
		if err := rows.Scan(&rev.Version, &rev.Body, &rev.ActorID, &rev.OccurredAt, &rev.Provenance); err != nil {
			return nil, err
		}
		out = append(out, rev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (r *IssueReader) ListNoteRevisions(ctx context.Context, actor, issueID, noteID string, beforeVersion int64, limit int) ([]issues.NoteRevision, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(noteID) {
		return nil, issues.ErrIssueUnavailable
	}
	if limit <= 0 || limit > 25 {
		limit = 25
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return nil, err
	}
	var projectID, noteAuthorID, noteVis string
	var role *projects.Role
	if err := tx.QueryRow(ctx, cte+`
		SELECT ai.project_id::text, n.author_id, ai.read_role, n.visibility
		FROM authorized_issues ai
		JOIN issue_notes n ON n.issue_id = ai.id AND n.id = $5::uuid AND n.retired_at IS NULL
		WHERE ai.id = $4::uuid`, append(args, issueID, noteID)...).Scan(&projectID, &noteAuthorID, &role, &noteVis); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, issues.ErrIssueUnavailable
		}
		return nil, err
	}
	privateThreshold := projects.Developer
	if err := tx.QueryRow(ctx, `SELECT private_threshold FROM issue_note_policies WHERE project_id=$1::uuid`, projectID).Scan(&privateThreshold); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if noteVis == "private" && (role == nil || *role < privateThreshold) {
		return nil, issues.ErrIssueUnavailable
	}
	prof, err := r.readFormattingPolicyTx(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	if actor != noteAuthorID && (role == nil || *role < prof.RevisionViewThreshold) {
		return nil, issues.ErrRevisionForbidden
	}
	rows, err := tx.Query(ctx, `SELECT version, actor_id, previous_body, body, created_at
		FROM read_note_revisions($1::uuid, $2::uuid, $3, $4)`, issueID, noteID, beforeVersion, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []issues.NoteRevision{}
	for rows.Next() {
		var rev issues.NoteRevision
		if err := rows.Scan(&rev.Version, &rev.ActorID, &rev.PreviousBody, &rev.Body, &rev.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, rev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) < limit && (beforeVersion <= 0 || beforeVersion > 1) {
		var firstVer int64
		var origBody string
		var firstAt *time.Time
		if err := tx.QueryRow(ctx, `SELECT version, previous_body, created_at FROM issue_note_revisions
			WHERE issue_id=$1::uuid AND note_id=$2::uuid ORDER BY version ASC LIMIT 1`, issueID, noteID).Scan(&firstVer, &origBody, &firstAt); err == nil && firstVer == 2 {
			var actorPtr *string
			if noteAuthorID != "" {
				a := noteAuthorID
				actorPtr = &a
			}
			out = append(out, issues.NoteRevision{
				Version:      1,
				ActorID:      actorPtr,
				PreviousBody: "",
				Body:         origBody,
				CreatedAt:    firstAt,
			})
		}
	}
	return out, tx.Commit(ctx)
}
