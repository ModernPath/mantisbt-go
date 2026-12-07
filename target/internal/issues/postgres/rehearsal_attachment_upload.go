package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

// ReadAttachmentUpload supplies the current authorized limits for the fixture form.
func (r *IssueReader) ReadAttachmentUpload(ctx context.Context, actor, issueID, noteID string) (issues.AttachmentUploadPolicy, error) {
	if actor == "" || !validAttachmentUploadScope(issueID, noteID) {
		return issues.AttachmentUploadPolicy{}, issues.ErrAttachmentUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.AttachmentUploadPolicy{}, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.AttachmentUploadPolicy{}, err
	}
	policy, err := readAttachmentUploadPolicy(ctx, tx, cte, append(args, issueID, noteID), actor)
	if err != nil {
		return issues.AttachmentUploadPolicy{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.AttachmentUploadPolicy{}, err
	}
	return policy, nil
}

// UploadAttachments checks the parent after taking the shared issue lock and saves the batch as one write.
func (r *IssueReader) UploadAttachments(ctx context.Context, actor string, draft issues.AttachmentUploadDraft) (issues.AttachmentUploadResult, error) {
	if actor == "" || !validAttachmentUploadScope(draft.IssueID, draft.NoteID) {
		return issues.AttachmentUploadResult{}, issues.ErrAttachmentUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	defer rollbackNoteWrite(tx)
	cte, args, err := r.lockAuthorizedNoteIssue(ctx, tx, actor, draft.IssueID)
	if errors.Is(err, issues.ErrIssueUnavailable) {
		return issues.AttachmentUploadResult{}, issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	policy, err := readAttachmentUploadPolicy(ctx, tx, cte, append(args, draft.NoteID), actor)
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	media, err := draft.Validate(policy)
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	fingerprint := attachmentUploadFingerprint(draft.Files)
	result := issues.AttachmentUploadResult{ProjectID: policy.ProjectID}
	var previous []byte
	err = tx.QueryRow(ctx, `SELECT attachment_ids::text[], fingerprint FROM issue_rehearsal_attachment_receipts
		WHERE actor_id=$1 AND issue_id=$2::uuid AND note_scope=$3 AND submission_key=$4`,
		actor, draft.IssueID, draft.NoteID, draft.SubmissionKey).Scan(&result.AttachmentIDs, &previous)
	if err == nil {
		if !bytes.Equal(previous, fingerprint) {
			return issues.AttachmentUploadResult{}, issues.ErrAttachmentUploadConflict
		}
		result.Replayed = true
		if err := tx.Commit(ctx); err != nil {
			return issues.AttachmentUploadResult{}, err
		}
		return result, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return issues.AttachmentUploadResult{}, err
	}
	if policy.ReadOnly {
		return issues.AttachmentUploadResult{}, issues.ErrAttachmentUploadReadOnly
	}

	result.AttachmentIDs, err = writeAttachmentBatch(ctx, tx, actor, draft, media, fingerprint)
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	return result, nil
}

func validAttachmentUploadScope(issueID, noteID string) bool {
	return issues.ValidID(issueID) && (noteID == "" || issues.ValidID(noteID))
}

func readAttachmentUploadPolicy(ctx context.Context, tx pgx.Tx, cte string, args []any, actor string) (issues.AttachmentUploadPolicy, error) {
	var policy issues.AttachmentUploadPolicy
	var reporter, status, noteAuthor string
	var role *projects.Role
	var uploadThreshold, otherEditThreshold, readonlyOverride projects.Role
	var enabled, allowReporter bool
	err := tx.QueryRow(ctx, cte+`
		SELECT i.id::text, i.project_id::text, COALESCE(selected.id::text, ''), i.reporter_id, i.status, i.read_role,
			COALESCE(selected.author_id, ''), COALESCE(policy.enabled, false), COALESCE(policy.upload_threshold, 25),
			COALESCE(policy.allow_reporter_upload, false), COALESCE(policy.max_bytes, 0), COALESCE(policy.max_files, 0),
			COALESCE(note_action.other_edit_threshold, 55), COALESCE(note_action.readonly_override, 70)
		FROM authorized_issues i
		LEFT JOIN issue_notes selected ON selected.issue_id=i.id AND selected.id=NULLIF($5, '')::uuid
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		LEFT JOIN issue_rehearsal_attachment_policy policy ON policy.project_id=i.project_id
		LEFT JOIN issue_rehearsal_note_policy note_action ON note_action.project_id=i.project_id
		WHERE i.id=$4::uuid AND ($5='' OR EXISTS (
			SELECT 1`+visibleIssueNotesSource+` AND note.id=selected.id
		))`, args...).Scan(&policy.IssueID, &policy.ProjectID, &policy.NoteID,
		&reporter, &status, &role, &noteAuthor, &enabled, &uploadThreshold, &allowReporter,
		&policy.MaxBytes, &policy.MaxFiles, &otherEditThreshold, &readonlyOverride)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.AttachmentUploadPolicy{}, issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return issues.AttachmentUploadPolicy{}, err
	}
	if !enabled || role == nil || !role.Valid() || !uploadThreshold.Valid() || !readonlyOverride.Valid() ||
		policy.MaxBytes < 1 || policy.MaxBytes > math.MaxInt32 || policy.MaxFiles < 1 ||
		(*role < uploadThreshold && !(allowReporter && reporter == actor)) {
		return issues.AttachmentUploadPolicy{}, issues.ErrAttachmentUploadForbidden
	}
	if policy.NoteID != "" && noteAuthor != actor && (!otherEditThreshold.Valid() || *role < otherEditThreshold) {
		return issues.AttachmentUploadPolicy{}, issues.ErrAttachmentUploadForbidden
	}
	policy.ReadOnly = noteStatusReadOnly(status, *role, readonlyOverride)
	return policy, nil
}

func attachmentUploadFingerprint(files []issues.AttachmentUploadFile) []byte {
	hash := sha256.New()
	var size [8]byte
	for _, file := range files {
		binary.BigEndian.PutUint64(size[:], uint64(len(file.Name)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write([]byte(file.Name))
		binary.BigEndian.PutUint64(size[:], uint64(len(file.Content)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write(file.Content)
	}
	return hash.Sum(nil)
}

func writeAttachmentBatch(ctx context.Context, tx pgx.Tx, actor string, draft issues.AttachmentUploadDraft, media []string, fingerprint []byte) ([]string, error) {
	ids := make([]string, 0, len(draft.Files))
	var created time.Time
	for index, file := range draft.Files {
		var id string
		err := tx.QueryRow(ctx, `INSERT INTO issue_rehearsal_attachments
			(id, issue_id, note_id, author_id, filename, content_type, content, byte_count, created_at)
			VALUES (gen_random_uuid(), $1::uuid, NULLIF($2, '')::uuid, $3, $4, $5, $6, $7, statement_timestamp())
			RETURNING id::text, created_at`, draft.IssueID, draft.NoteID, actor, file.Name, media[index], file.Content, len(file.Content)).Scan(&id, &created)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_rehearsal_attachment_activity
			(attachment_id, issue_id, note_id, actor_id, event_type, created_at)
			VALUES ($1::uuid, $2::uuid, NULLIF($3, '')::uuid, $4, 'attachment_added', $5)`,
			id, draft.IssueID, draft.NoteID, actor, created); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_rehearsal_attachment_receipts
		(actor_id, issue_id, note_scope, submission_key, fingerprint, attachment_ids)
		VALUES ($1, $2::uuid, $3, $4, $5, $6::text[]::uuid[])`, actor, draft.IssueID, draft.NoteID, draft.SubmissionKey, fingerprint, ids); err != nil {
		return nil, err
	}
	if err := touchNoteIssue(ctx, tx, draft.IssueID, created); err != nil {
		return nil, err
	}
	return ids, nil
}
