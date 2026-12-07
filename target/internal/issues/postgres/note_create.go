package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

const selectNoteWritePolicy = `
	COALESCE(policy.add_threshold, 25), COALESCE(policy.private_threshold, 25),
	COALESCE(policy.readonly_override, 70)`

// Epic 945 S2: serialize retries with the issue lock and store the note, scoped
// activity, issue update timestamp and receipt in one transaction.
func (r *IssueReader) CreateNote(ctx context.Context, actor string, draft issues.NoteDraft) (issues.NoteCreation, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) {
		return issues.NoteCreation{}, issues.ErrIssueUnavailable
	}
	draft, err := draft.Normalize()
	if err != nil {
		return issues.NoteCreation{}, err
	}
	fingerprint := sha256.Sum256([]byte(draft.Visibility + "\x00" + draft.Body))
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.NoteCreation{}, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()

	var guardedProject string
	if len(draft.Attachments.Files) != 0 {
		err := tx.QueryRow(ctx, `SELECT project_id::text FROM issues WHERE id=$1::uuid`, draft.IssueID).Scan(&guardedProject)
		if errors.Is(err, pgx.ErrNoRows) {
			err = issues.ErrIssueUnavailable
		}
		if err != nil {
			return issues.NoteCreation{}, err
		}
		if err := LockAttachmentAuthorization(ctx, tx, actor, guardedProject); err != nil {
			return issues.NoteCreation{}, err
		}
	}
	scope, cte, args, err := r.lockNoteIssue(ctx, tx, actor, draft.IssueID)
	if err != nil {
		return issues.NoteCreation{}, err
	}
	var files []issues.AttachmentContent
	if guardedProject != "" {
		if scope.projectID != guardedProject {
			return issues.NoteCreation{}, issues.ErrIssueUnavailable
		}
		if err := scope.authorize(draft.Visibility); err != nil {
			return issues.NoteCreation{}, err
		}
		policy, err := readAttachmentUploadPolicy(ctx, tx, cte, args, actor, "")
		if err != nil {
			return issues.NoteCreation{}, err
		}
		var fileDigest [32]byte
		files, fileDigest, err = draft.Attachments.Process(policy, draft.SubmissionKey, issues.NoteFormScalarBytes, issues.NoteFormScalarParts)
		if err != nil {
			return issues.NoteCreation{}, err
		}
		fingerprint = issues.ParentAttachmentFingerprint(fingerprint, fileDigest)
	}
	result := issues.NoteCreation{ProjectID: scope.projectID}
	var previous []byte
	var readable bool
	err = tx.QueryRow(ctx, cte+`SELECT receipt.note_id::text, receipt.fingerprint, visible.id IS NOT NULL
		FROM issue_note_receipts receipt
		JOIN authorized_issues i ON i.id=receipt.issue_id
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		LEFT JOIN LATERAL (`+VisibleIssueNotes+`) visible ON visible.id=receipt.note_id
		WHERE receipt.actor_id=$1 AND receipt.issue_id=$4::uuid AND receipt.submission_key=$5`,
		append(args, draft.SubmissionKey)...).Scan(&result.ID, &previous, &readable)
	if err == nil {
		if !readable {
			return issues.NoteCreation{}, issues.ErrIssueUnavailable
		}
		if !bytes.Equal(previous, fingerprint[:]) {
			return issues.NoteCreation{}, issues.ErrNoteConflict
		}
		return result, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return issues.NoteCreation{}, err
	}
	if err := scope.authorize(draft.Visibility); err != nil {
		return issues.NoteCreation{}, err
	}

	var created time.Time
	err = tx.QueryRow(ctx, `INSERT INTO issue_notes (issue_id, author_id, note, visibility, created_at)
		VALUES ($1::uuid, $2, $3, $4, clock_timestamp()) RETURNING id::text, created_at`,
		draft.IssueID, actor, draft.Body, draft.Visibility).Scan(&result.ID, &created)
	if err != nil {
		return issues.NoteCreation{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_note_activity (note_id, issue_id, actor_id, event_type, created_at)
		VALUES ($1::uuid, $2::uuid, $3, 'note_added', $4)`, result.ID, draft.IssueID, actor, created); err != nil {
		return issues.NoteCreation{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE issues SET updated_at=GREATEST(updated_at, $2::timestamptz) WHERE id=$1::uuid`,
		draft.IssueID, created); err != nil {
		return issues.NoteCreation{}, err
	}
	if len(files) != 0 {
		if _, err := saveAttachmentFiles(ctx, tx, actor, draft.IssueID, result.ID, files); err != nil {
			return issues.NoteCreation{}, err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_note_receipts (actor_id, issue_id, submission_key, fingerprint, note_id)
		VALUES ($1, $2::uuid, $3, $4, $5::uuid)`, actor, draft.IssueID, draft.SubmissionKey, fingerprint[:], result.ID); err != nil {
		return issues.NoteCreation{}, err
	}
	return result, tx.Commit(ctx)
}

// NoteAttachmentFormPolicy supplies the picker limits to an already-authorized note composer.
func (r *IssueReader) NoteAttachmentFormPolicy(ctx context.Context, actor, issueID string) (issues.AttachmentUploadPolicy, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.AttachmentUploadPolicy{}, err
	}
	defer rollbackNoteTransaction(tx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.AttachmentUploadPolicy{}, err
	}
	policy, err := readAttachmentUploadPolicy(ctx, tx, cte, append(args, issueID), actor, "")
	if err != nil {
		return issues.AttachmentUploadPolicy{}, err
	}
	policy.Limits, err = policy.ParentFormLimits(issues.NoteFormScalarBytes, issues.NoteFormScalarParts)
	if err != nil {
		return issues.AttachmentUploadPolicy{}, err
	}
	return policy, tx.Commit(ctx)
}

type noteIssueScope struct {
	projectID        string
	status           string
	role             *projects.Role
	addThreshold     projects.Role
	privateThreshold projects.Role
	readonlyOverride projects.Role
}

func (s noteIssueScope) authorize(visibility string) error {
	if s.role == nil || !s.role.Valid() || !s.addThreshold.Valid() || !s.privateThreshold.Valid() ||
		!s.readonlyOverride.Valid() || *s.role < s.addThreshold || (visibility == "private" && *s.role < s.privateThreshold) {
		return issues.ErrNoteForbidden
	}
	if (s.status == "resolved" || s.status == "closed") && *s.role < s.readonlyOverride {
		return issues.ErrNoteReadOnly
	}
	return nil
}

func (r *IssueReader) lockNoteIssue(ctx context.Context, tx pgx.Tx, actor, issueID string) (noteIssueScope, string, []any, error) {
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return noteIssueScope{}, "", nil, err
	}
	var lockedID string
	err = tx.QueryRow(ctx, cte+`SELECT parent.id::text FROM issues parent
		JOIN authorized_issues visible ON visible.id=parent.id
		WHERE parent.id=$4::uuid FOR UPDATE OF parent`, append(args, issueID)...).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return noteIssueScope{}, "", nil, issues.ErrIssueUnavailable
	}
	if err != nil {
		return noteIssueScope{}, "", nil, err
	}

	// The lock can wait for an earlier issue change. Refresh the Projects input
	// and the owning issue's note policy after the wait before deciding access.
	cte, args, err = r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return noteIssueScope{}, "", nil, err
	}
	args = append(args, issueID)
	var scope noteIssueScope
	err = tx.QueryRow(ctx, cte+`SELECT i.project_id::text, i.status, i.read_role, `+selectNoteWritePolicy+`
		FROM authorized_issues i LEFT JOIN issue_note_policies policy ON policy.project_id=i.project_id
		WHERE i.id=$4::uuid`, args...).Scan(&scope.projectID, &scope.status, &scope.role,
		&scope.addThreshold, &scope.privateThreshold, &scope.readonlyOverride)
	if errors.Is(err, pgx.ErrNoRows) {
		err = issues.ErrIssueUnavailable
	}
	return scope, cte, args, err
}
