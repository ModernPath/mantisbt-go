package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrImportConflict marks an imported row whose legacy number or identity a
// Go row already holds. Epic 974, SR-380 c:b0d71277
var ErrImportConflict = errors.New("an issue row already holds this legacy identity")

// Importer writes imported Issues rows inside the caller's transaction. It
// is the Issues side of the Migration import ports (EC-1).
type Importer struct{}

// ImportedIssue is one transformed legacy issue. SR-379 c:9c887623
type ImportedIssue struct {
	ID, ProjectID, CategoryID, ReporterID              string
	AssigneeID                                         *string
	Summary, Description, Steps, AdditionalInformation string
	Status, Resolution, Visibility                     string
	LegacyID, LegacyStatus, LegacyResolution           int64
	Severity, Priority, Reproducibility, Projection    int64
	Build, Version, FixedInVersion, TargetVersion      string
	Platform, OS, OSBuild                              string
	Sticky                                             bool
	CreatedAt, UpdatedAt                               time.Time
}

// ImportedEvent is a legacy history event.
type ImportedEvent struct {
	IssueID   string
	NoteID    *string
	ActorID   string
	EventType string
	CreatedAt time.Time
}

// ImportedNote is one transformed legacy note.
type ImportedNote struct {
	ID, IssueID, SourceInstance, AuthorID, Body, Visibility string
	LegacyID                                                int64
	CreatedAt                                               time.Time
}

// ImportedAttachment is a database-stored legacy attachment.
type ImportedAttachment struct {
	ID, IssueID, UploaderID, Filename, MediaType string
	NoteID                                       *string
	Bytes                                        []byte
	SourceInstance, SourceFileID                 string
}

func exists(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (`+sql+`)`, args...).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return ErrImportConflict
	}
	return nil
}

// InsertActorAlias links a legacy account number to a Go actor.
func (Importer) InsertActorAlias(ctx context.Context, tx pgx.Tx, legacyID int64, actorID string) error {
	if err := exists(ctx, tx, `SELECT 1 FROM legacy_actor_aliases WHERE legacy_actor_id=$1 OR actor_id=$2`, legacyID, actorID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO legacy_actor_aliases (legacy_actor_id, actor_id) VALUES ($1, $2)`, legacyID, actorID)
	return err
}

// InsertIssue writes a legacy issue with its codes and times.
func (Importer) InsertIssue(ctx context.Context, tx pgx.Tx, issue ImportedIssue) error {
	if err := exists(ctx, tx, `SELECT 1 FROM issues WHERE id=$1::uuid OR legacy_issue_id=$2`, issue.ID, issue.LegacyID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps,
		additional_information, status, resolution, visibility, assignee_id, created_at, updated_at, legacy_issue_id,
		severity, priority, projection, reproducibility, legacy_status, legacy_resolution, build, version,
		fixed_in_version, target_version, platform, os, os_build, sticky)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
		$19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29)`,
		issue.ID, issue.ProjectID, issue.CategoryID, issue.ReporterID, issue.Summary, issue.Description, issue.Steps,
		issue.AdditionalInformation, issue.Status, issue.Resolution, issue.Visibility, issue.AssigneeID,
		issue.CreatedAt, issue.UpdatedAt, issue.LegacyID, issue.Severity, issue.Priority, issue.Projection,
		issue.Reproducibility, issue.LegacyStatus, issue.LegacyResolution, issue.Build, issue.Version,
		issue.FixedInVersion, issue.TargetVersion, issue.Platform, issue.OS, issue.OSBuild, issue.Sticky)
	return err
}

// InsertIssueHistory writes an issue history event; the identity column
// assigns its ID. EC-3
func (Importer) InsertIssueHistory(ctx context.Context, tx pgx.Tx, event ImportedEvent) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO issue_history (issue_id, actor_id, event_type, created_at)
		VALUES ($1::uuid, $2, $3, $4) RETURNING id`, event.IssueID, event.ActorID, event.EventType, event.CreatedAt).Scan(&id)
	return id, err
}

// InsertNote writes a legacy note with its source identity.
func (Importer) InsertNote(ctx context.Context, tx pgx.Tx, note ImportedNote) error {
	if err := exists(ctx, tx, `SELECT 1 FROM issue_notes WHERE id=$1::uuid OR legacy_note_id=$2::bigint
		OR (source_instance=$3 AND source_note_id=$2::bigint)`, note.ID, note.LegacyID, note.SourceInstance); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO issue_notes (id, issue_id, legacy_note_id, author_id, note, visibility,
		created_at, source_instance, source_note_id) VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9)`,
		note.ID, note.IssueID, note.LegacyID, note.AuthorID, note.Body, note.Visibility, note.CreatedAt, note.SourceInstance, note.LegacyID)
	return err
}

// InsertNoteActivity writes a legacy note event with its note, so the
// issue reader shows it only with a visible note.
func (Importer) InsertNoteActivity(ctx context.Context, tx pgx.Tx, event ImportedEvent) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO issue_note_activity (issue_id, note_id, actor_id, event_type, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5) RETURNING id`, event.IssueID, event.NoteID, event.ActorID, event.EventType, event.CreatedAt).Scan(&id)
	return id, err
}

// InsertAttachmentActivity writes a legacy file event with its note, if any.
func (Importer) InsertAttachmentActivity(ctx context.Context, tx pgx.Tx, event ImportedEvent) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO issue_attachment_activity (issue_id, note_id, actor_id, event_type, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5) RETURNING id`, event.IssueID, event.NoteID, event.ActorID, event.EventType, event.CreatedAt).Scan(&id)
	return id, err
}

// InsertRelationship writes a directed issue relationship.
func (Importer) InsertRelationship(ctx context.Context, tx pgx.Tx, sourceIssueID, targetIssueID string, relationshipType int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO issue_relationships (source_issue_id, target_issue_id, relationship_type)
		VALUES ($1::uuid, $2::uuid, $3)`, sourceIssueID, targetIssueID, relationshipType)
	return err
}

// InsertMonitor writes an issue monitor.
func (Importer) InsertMonitor(ctx context.Context, tx pgx.Tx, issueID, actorID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO issue_monitors (issue_id, actor_id) VALUES ($1::uuid, $2)`, issueID, actorID)
	return err
}

// InsertAttachment writes attachment bytes and their source alias; the
// removal identity keeps its database default.
func (Importer) InsertAttachment(ctx context.Context, tx pgx.Tx, attachment ImportedAttachment) error {
	if err := exists(ctx, tx, `SELECT 1 FROM issue_attachments WHERE id=$1::uuid UNION ALL
		SELECT 1 FROM issue_attachment_source_aliases WHERE source_instance=$2 AND source_entity='bug_file' AND source_file_id=$3`,
		attachment.ID, attachment.SourceInstance, attachment.SourceFileID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_attachments (id, issue_id, note_id, uploader_id, filename, media_type, byte_count, bytes)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8)`, attachment.ID, attachment.IssueID, attachment.NoteID,
		attachment.UploaderID, attachment.Filename, attachment.MediaType, len(attachment.Bytes), attachment.Bytes); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO issue_attachment_source_aliases (source_instance, source_entity, source_file_id, attachment_id)
		VALUES ($1, 'bug_file', $2, $3::uuid)`, attachment.SourceInstance, attachment.SourceFileID, attachment.ID)
	return err
}
