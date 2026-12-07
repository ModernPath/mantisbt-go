package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

type transactionStarter interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

type Store struct {
	db transactionStarter
}

func New(db transactionStarter) *Store { return &Store{db: db} }

func (s *Store) ReportAttachmentPolicy(ctx context.Context, actor, projectID string) (issues.AttachmentUploadPolicy, error) {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.AttachmentUploadPolicy{}, err
	}
	defer rollbackNoteTransaction(tx)
	options, err := projectstore.ReportOptionsIn(ctx, tx, actor, projectID)
	if errors.Is(err, projects.ErrUnavailable) {
		return issues.AttachmentUploadPolicy{}, issues.ErrProjectUnavailable
	}
	if err != nil {
		return issues.AttachmentUploadPolicy{}, err
	}
	policy, err := readReportAttachmentPolicy(ctx, tx, actor, projectID, options.Initial.Status)
	if err != nil {
		return policy, err
	}
	return policy, tx.Commit(ctx)
}

func readReportAttachmentPolicy(ctx context.Context, tx pgx.Tx, actor, projectID, issueStatus string) (issues.AttachmentUploadPolicy, error) {
	var policy issues.AttachmentUploadPolicy
	var allowed, reporterOverride bool
	var role *projects.Role
	var threshold, readOnlyOverride projects.Role
	var fileBytes int64
	var fileCount int
	err := tx.QueryRow(ctx, `SELECT COALESCE(m.role_level,a.role_level), COALESCE(note_policy.readonly_override,70),
		COALESCE(policy.enabled,true), COALESCE(policy.upload_threshold,25), COALESCE(policy.allow_reporter,true),
		COALESCE(policy.max_file_bytes,5242880), COALESCE(policy.max_files,10),
		COALESCE(policy.allowed_extensions,ARRAY[]::text[]), COALESCE(policy.denied_extensions,ARRAY['svg']::text[]),
		COALESCE(policy.media_types,'{}'::jsonb) FROM projects p
		LEFT JOIN project_members m ON m.project_id=p.id AND m.actor_id=$1
		LEFT JOIN project_actor_roles a ON a.actor_id=$1
		LEFT JOIN issue_attachment_upload_policies policy ON policy.project_id=p.id
		LEFT JOIN issue_note_policies note_policy ON note_policy.project_id=p.id
		WHERE p.id=$2::uuid`, actor, projectID).Scan(&role, &readOnlyOverride, &allowed, &threshold,
		&reporterOverride, &fileBytes, &fileCount, &policy.Allow, &policy.Deny, &policy.MediaTypes)
	if errors.Is(err, pgx.ErrNoRows) {
		return policy, issues.ErrProjectUnavailable
	}
	if err != nil {
		return policy, err
	}
	// The verified reporter of the new issue is the actor submitting the report.
	if !allowed || (!reporterOverride && (role == nil || !role.Valid() || *role < threshold)) ||
		((issueStatus == "resolved" || issueStatus == "closed") && (role == nil || !role.Valid() || *role < readOnlyOverride)) {
		return policy, issues.ErrAttachmentUploadForbidden
	}
	policy.Limits, err = issues.NewAttachmentUploadLimits(fileBytes, fileCount)
	if err != nil {
		return policy, err
	}
	policy.Limits, err = policy.ParentFormLimits(issues.ReportAttachmentScalarBytes, issues.ReportAttachmentScalarParts)
	if err != nil {
		return policy, err
	}
	return policy, policy.Validate()
}

// SaveReport serializes retries for one actor/project/key, then writes issue, history and receipt together.
// SR-322-0
func (s *Store) SaveReport(ctx context.Context, actor, submissionKey string, report issues.Report, initial issues.InitialState) (string, error) {
	key, err := json.Marshal([3]string{actor, report.Project, submissionKey})
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	lock := sha256.Sum256(key)
	fingerprint := sha256.Sum256(encoded)
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return "", err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	var files []issues.AttachmentContent
	if len(report.Attachments.Files) != 0 {
		if err := LockAttachmentAuthorization(ctx, tx, actor, report.Project); err != nil {
			return "", err
		}
		options, err := projectstore.ReportOptionsIn(ctx, tx, actor, report.Project)
		if errors.Is(err, projects.ErrUnavailable) {
			return "", issues.ErrProjectUnavailable
		}
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(options.Categories, func(category projects.Category) bool { return category.ID == report.Category }) {
			return "", issues.ErrProjectUnavailable
		}
		initial = issues.InitialState(options.Initial)
		policy, err := readReportAttachmentPolicy(ctx, tx, actor, report.Project, initial.Status)
		if err != nil {
			return "", err
		}
		var batchFingerprint [32]byte
		files, batchFingerprint, err = report.Attachments.Process(policy, submissionKey, issues.ReportAttachmentScalarBytes, issues.ReportAttachmentScalarParts)
		if err != nil {
			return "", err
		}
		fingerprint = issues.ParentAttachmentFingerprint(fingerprint, batchFingerprint)
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(binary.BigEndian.Uint64(lock[:8]))); err != nil {
		return "", err
	}
	var id string
	var previous []byte
	err = tx.QueryRow(ctx, `
		SELECT issue_id::text, fingerprint
		FROM issue_submission_receipts
		WHERE actor_id=$1 AND project_id=$2 AND submission_key=$3
	`, actor, report.Project, submissionKey).Scan(&id, &previous)
	if err == nil {
		if !bytes.Equal(previous, fingerprint[:]) {
			return "", issues.ErrSubmissionConflict
		}
		return id, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO issues (
			project_id, category_id, reporter_id, summary, description, steps, additional_information,
			status, resolution, visibility
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		RETURNING id::text
	`, report.Project, report.Category, actor, report.Summary, report.Description, report.Steps, report.Additional,
		initial.Status, initial.Resolution, initial.Visibility).Scan(&id)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1,$2,'issue_created')
	`, id, actor); err != nil {
		return "", err
	}
	if len(files) != 0 {
		if _, err := saveAttachmentFiles(ctx, tx, actor, id, "", files); err != nil {
			return "", err
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO issue_submission_receipts (actor_id, project_id, submission_key, fingerprint, issue_id)
		VALUES ($1,$2,$3,$4,$5)
	`, actor, report.Project, submissionKey, fingerprint[:], id); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}
