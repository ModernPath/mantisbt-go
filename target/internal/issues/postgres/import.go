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

// InsertActorAlias links a legacy account number to a Go actor.
func (Importer) InsertActorAlias(ctx context.Context, tx pgx.Tx, legacyID int64, actorID string) error {
	return errors.New("not implemented")
}

// InsertIssue writes a legacy issue with its codes and times.
func (Importer) InsertIssue(ctx context.Context, tx pgx.Tx, issue ImportedIssue) error {
	return errors.New("not implemented")
}

// InsertIssueHistory writes an issue history event; the identity column
// assigns its ID. EC-3
func (Importer) InsertIssueHistory(ctx context.Context, tx pgx.Tx, event ImportedEvent) (int64, error) {
	return 0, errors.New("not implemented")
}

// InsertNote writes a legacy note with its source identity.
func (Importer) InsertNote(ctx context.Context, tx pgx.Tx, note ImportedNote) error {
	return errors.New("not implemented")
}

// InsertNoteActivity writes a legacy note event with its note, so the
// issue reader shows it only with a visible note.
func (Importer) InsertNoteActivity(ctx context.Context, tx pgx.Tx, event ImportedEvent) (int64, error) {
	return 0, errors.New("not implemented")
}

// InsertAttachmentActivity writes a legacy file event with its note, if any.
func (Importer) InsertAttachmentActivity(ctx context.Context, tx pgx.Tx, event ImportedEvent) (int64, error) {
	return 0, errors.New("not implemented")
}

// InsertRelationship writes a directed issue relationship.
func (Importer) InsertRelationship(ctx context.Context, tx pgx.Tx, sourceIssueID, targetIssueID string, relationshipType int64) error {
	return errors.New("not implemented")
}

// InsertMonitor writes an issue monitor.
func (Importer) InsertMonitor(ctx context.Context, tx pgx.Tx, issueID, actorID string) error {
	return errors.New("not implemented")
}

// InsertAttachment writes attachment bytes and their source alias; the
// removal identity keeps its database default.
func (Importer) InsertAttachment(ctx context.Context, tx pgx.Tx, attachment ImportedAttachment) error {
	return errors.New("not implemented")
}
