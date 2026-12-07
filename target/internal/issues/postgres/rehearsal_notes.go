package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

// ReadIssueNotes projects imported notes only through the feature-gated rehearsal route.
func (r *IssueReader) ReadIssueNotes(ctx context.Context, actor, issueID string) ([]issues.Note, error) {
	if actor == "" || !issues.ValidID(issueID) {
		return nil, issues.ErrIssueUnavailable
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
	notes, err := r.readIssueNotes(ctx, tx, cte, append(args, issueID))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return notes, nil
}

func (r *IssueReader) readIssueNotes(ctx context.Context, tx pgx.Tx, cte string, args []any) ([]issues.Note, error) {
	stored, actorIDs, err := readVisibleNotes(ctx, tx, cte, args)
	if err != nil {
		return nil, err
	}
	labels, err := r.importedActorLabels(ctx, tx, actorIDs)
	if err != nil {
		return nil, err
	}
	for index := range stored {
		label, ok := r.displayName(labels, stored[index].Author)
		if !ok || label == "" {
			return nil, issues.ErrIssueProjection
		}
		stored[index].Author = label
	}
	return stored, nil
}

func (r *IssueReader) importedActorLabels(ctx context.Context, tx pgx.Tx, actorIDs []string) (map[string]string, error) {
	if r.historical == nil || len(actorIDs) == 0 {
		return nil, nil
	}
	return r.historical.Labels(ctx, tx, actorIDs)
}

func readVisibleNotes(ctx context.Context, tx pgx.Tx, cte string, args []any) ([]issues.Note, []string, error) {
	rows, err := tx.Query(ctx, cte+`
		SELECT visible.id::text, visible.note, visible.author_id, visible.visibility, visible.created_at, visible.updated_at
		FROM authorized_issues i
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		LEFT JOIN LATERAL (
			SELECT note.id, note.note, note.author_id, note.visibility, note.created_at, note.updated_at`+visibleIssueNotesSource+`
		) visible ON TRUE
		WHERE i.id=$4::uuid
		ORDER BY visible.created_at, visible.id`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var authorized bool
	notes := make([]issues.Note, 0)
	var actorIDs []string
	seen := make(map[string]bool)
	for rows.Next() {
		authorized = true
		var id, body, author, visibility *string
		var createdAt, updatedAt *time.Time
		if err := rows.Scan(&id, &body, &author, &visibility, &createdAt, &updatedAt); err != nil {
			return nil, nil, err
		}
		if id == nil {
			continue
		}
		if body == nil || author == nil || visibility == nil || createdAt == nil || updatedAt == nil {
			return nil, nil, issues.ErrIssueProjection
		}
		notes = append(notes, issues.Note{
			ID: *id, Body: *body, Author: *author, Visibility: *visibility, CreatedAt: createdAt.UTC(), UpdatedAt: updatedAt.UTC(),
		})
		if !seen[*author] {
			actorIDs = append(actorIDs, *author)
			seen[*author] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if !authorized {
		return nil, nil, issues.ErrIssueUnavailable
	}
	return notes, actorIDs, nil
}
