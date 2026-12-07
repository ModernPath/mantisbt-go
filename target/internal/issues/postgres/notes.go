package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

// VisibleIssueNotes is the Issues-owned projection for SR-128-0. Its caller
// supplies the trusted actor, authorized issue and effective-role SQL aliases.
// An invalid note threshold does not make another actor's private note visible.
const VisibleIssueNotes = `SELECT note.id, note.note, note.legacy_note_id, note.author_id, note.visibility, note.created_at
		FROM issue_notes note
		WHERE note.issue_id=i.id AND note.retired_at IS NULL AND (
			note.visibility='public' OR
			(note.visibility='private' AND (note.author_id=$1 OR
				i.read_role >= ` + privateNoteReadThreshold + `))
		)`

const privateNoteReadThreshold = `CASE WHEN note_policy.private_note_threshold IS NULL THEN 55
	WHEN note_policy.private_note_threshold IN (10,25,40,55,70) THEN note_policy.private_note_threshold
	ELSE NULL END`

// Epic 945 U1: the Inspector and Temporary search share the same note visibility.
func (r *IssueReader) readVisibleNotes(ctx context.Context, tx pgx.Tx, cte string, args []any, actor string) ([]issues.Note, error) {
	rows, err := tx.Query(ctx, cte+`SELECT visible.id::text, visible.note, visible.author_id,
		visible.visibility, visible.created_at, i.status, i.read_role, `+selectNoteEditPolicy+`, `+selectNoteVisibilityThresholds+`,
		COALESCE(policy.owner_delete_threshold, 55), COALESCE(policy.other_delete_threshold, 55)
		FROM authorized_issues i
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		LEFT JOIN issue_note_policies policy ON policy.project_id=i.project_id
		CROSS JOIN LATERAL (`+VisibleIssueNotes+`) visible
		WHERE i.id=$4::uuid ORDER BY visible.created_at NULLS FIRST, visible.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var notes []issues.Note
	for rows.Next() {
		var note issues.Note
		var authorID string
		var policy noteVisibilityPolicy
		var deletionPolicy noteEditPolicy
		if err := rows.Scan(&note.ID, &note.Body, &authorID, &note.Visibility, &note.CreatedAt,
			&policy.status, &policy.role, &policy.owner, &policy.other, &policy.override, &policy.ownerVisibility, &policy.otherVisibility,
			&deletionPolicy.owner, &deletionPolicy.other); err != nil {
			return nil, err
		}
		note.CanEdit = policy.noteEditPolicy.authorize(authorID == actor) == nil
		note.CanChangeVisibility = policy.authorize(authorID == actor) == nil
		deletionPolicy.status, deletionPolicy.role, deletionPolicy.override = policy.status, policy.role, policy.override
		note.CanDelete = deletionPolicy.authorize(authorID == actor) == nil
		if author, ok := r.profiles.Username(authorID); ok && author != "" {
			note.Author = author
		} else {
			note.Author = "Unknown author"
		}
		notes = append(notes, note)
	}
	return notes, rows.Err()
}
