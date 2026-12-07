package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

const noteRevisionsLimit = 25

const noteRevisionScope = `
		FROM authorized_issues i
		JOIN issue_notes selected ON selected.issue_id=i.id
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		LEFT JOIN issue_rehearsal_note_policy policy ON policy.project_id=i.project_id
		WHERE i.id=$4::uuid AND EXISTS (
			SELECT 1` + visibleIssueNotesSource + ` AND note.id=selected.id
		) AND (selected.author_id=$1 OR i.read_role >= CASE
			WHEN policy.revision_view_threshold IS NULL THEN 55
			WHEN policy.revision_view_threshold IN (10,25,40,55,70) THEN policy.revision_view_threshold
			ELSE NULL END)`

// ReadNoteRevisions authorizes a live note and projects its bounded history in one snapshot.
func (r *IssueReader) ReadNoteRevisions(ctx context.Context, actor, issueID, noteID string, selectedVersion int64) (issues.NoteRevisionSeries, error) {
	return r.readNoteRevisions(ctx, actor, issueID, noteID, selectedVersion, false)
}

// ReadNoteRevisionsWithFormatting adds the owning project profile and authorized
// references for the rendered revision page. The underlying text is unchanged.
func (r *IssueReader) ReadNoteRevisionsWithFormatting(ctx context.Context, actor, issueID, noteID string, selectedVersion int64) (issues.NoteRevisionSeries, error) {
	return r.readNoteRevisions(ctx, actor, issueID, noteID, selectedVersion, true)
}

func (r *IssueReader) readNoteRevisions(ctx context.Context, actor, issueID, noteID string, selectedVersion int64, withFormatting bool) (issues.NoteRevisionSeries, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(noteID) || selectedVersion < 0 {
		return issues.NoteRevisionSeries{}, issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.NoteRevisionSeries{}, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.NoteRevisionSeries{}, err
	}
	series, err := r.readNoteRevisionSeries(ctx, tx, cte, append(args, issueID, noteID, selectedVersion, noteRevisionsLimit))
	if err != nil {
		return issues.NoteRevisionSeries{}, err
	}
	if withFormatting {
		texts := make([]string, 0, len(series.Revisions)*2)
		for _, revision := range series.Revisions {
			texts = append(texts, revision.Before, revision.After)
		}
		profile, err := r.TextFormatting(ctx, tx, actor, series.ProjectID, texts...)
		if err != nil {
			return issues.NoteRevisionSeries{}, err
		}
		series.Formatting = &profile
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.NoteRevisionSeries{}, err
	}
	return series, nil
}

func (r *IssueReader) readNoteRevisionSeries(ctx context.Context, tx pgx.Tx, cte string, args []any) (issues.NoteRevisionSeries, error) {
	// Pick the selected key and at most 24 other keys before loading bodies.
	rows, err := tx.Query(ctx, cte+`, revision_note AS (
			SELECT i.id AS issue_id, i.project_id, selected.id AS note_id`+noteRevisionScope+` AND selected.id=$5::uuid
		), selected_revision AS (
			SELECT n.issue_id, n.project_id, n.note_id, revision.version
			FROM revision_note n
			JOIN issue_rehearsal_note_revisions revision ON revision.issue_id=n.issue_id AND revision.note_id=n.note_id
			WHERE $6::bigint=0 OR revision.version=$6::bigint
			ORDER BY revision.version DESC LIMIT 1
		)
		SELECT chosen.issue_id::text, chosen.project_id::text, chosen.note_id::text, chosen.version,
			revision.version, revision.actor_id, revision.previous_body, revision.body, revision.created_at
		FROM selected_revision chosen
		CROSS JOIN LATERAL (
			SELECT chosen.version AS version
			UNION ALL
			(SELECT candidate.version FROM issue_rehearsal_note_revisions candidate
			 WHERE candidate.issue_id=chosen.issue_id AND candidate.note_id=chosen.note_id
			   AND candidate.version<>chosen.version
			 ORDER BY candidate.version DESC LIMIT ($7::integer - 1))
		) page
		JOIN issue_rehearsal_note_revisions revision ON revision.issue_id=chosen.issue_id
			AND revision.note_id=chosen.note_id AND revision.version=page.version
		ORDER BY revision.version DESC`, args...)
	if err != nil {
		return issues.NoteRevisionSeries{}, err
	}
	defer rows.Close()
	var series issues.NoteRevisionSeries
	var actorIDs []string
	seen := make(map[string]bool)
	for rows.Next() {
		var revision issues.NoteRevision
		if err := rows.Scan(&series.IssueID, &series.ProjectID, &series.NoteID, &series.SelectedVersion,
			&revision.Version, &revision.Editor, &revision.Before, &revision.After, &revision.CreatedAt); err != nil {
			return issues.NoteRevisionSeries{}, err
		}
		revision.CreatedAt = revision.CreatedAt.UTC()
		series.Revisions = append(series.Revisions, revision)
		if !seen[revision.Editor] {
			actorIDs = append(actorIDs, revision.Editor)
			seen[revision.Editor] = true
		}
	}
	if err := rows.Err(); err != nil {
		return issues.NoteRevisionSeries{}, err
	}
	if len(series.Revisions) == 0 {
		return issues.NoteRevisionSeries{}, issues.ErrIssueUnavailable
	}
	labels, err := r.importedActorLabels(ctx, tx, actorIDs)
	if err != nil {
		return issues.NoteRevisionSeries{}, err
	}
	for index := range series.Revisions {
		label, ok := r.displayName(labels, series.Revisions[index].Editor)
		if !ok || label == "" {
			return issues.NoteRevisionSeries{}, issues.ErrIssueProjection
		}
		series.Revisions[index].Editor = label
	}
	return series, nil
}

// ReadImportedConversationWithRevisionLinks exposes links only for visible notes with authorized history.
func (r *IssueReader) ReadImportedConversationWithRevisionLinks(ctx context.Context, tx pgx.Tx, actor, issueID string, includeVisibility, includeDeletion bool) (issues.ImportedConversation, error) {
	return r.readImportedConversation(ctx, tx, actor, issueID, includeVisibility, includeDeletion, true)
}

func readRevisionNoteIDs(ctx context.Context, tx pgx.Tx, cte string, args []any) ([]string, error) {
	rows, err := tx.Query(ctx, cte+`SELECT selected.id::text`+noteRevisionScope+`
		AND EXISTS (SELECT 1 FROM issue_rehearsal_note_revisions revision
			WHERE revision.issue_id=i.id AND revision.note_id=selected.id)
		ORDER BY selected.created_at, selected.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
