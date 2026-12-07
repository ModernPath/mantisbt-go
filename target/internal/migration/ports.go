package migration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrConflict marks a source row whose legacy number or project name is
// already held by a Go row that the key map does not link. SR-380 c:b0d71277
var ErrConflict = errors.New("a Go row already holds this source identity")

// Project is a transformed legacy project. SR-379 c:5774cc0e
type Project struct {
	ID                string
	LegacyID          int64
	Name              string
	Enabled           bool
	Public            bool
	ParentID          *string
	InitialStatus     string
	InitialResolution string
	InitialVisibility string
}

// Category is a Go category row: a legacy category's own row or its copy.
type Category struct {
	ID             string
	ProjectID      string
	Name           string
	Enabled        bool
	DefaultHandler *string
}

// Membership is a project membership with its role level.
type Membership struct {
	ProjectID string
	ActorID   string
	RoleLevel int16
}

// Issue is a transformed legacy issue. SR-379 c:9c887623
type Issue struct {
	ID                    string
	LegacyID              int64
	ProjectID             string
	CategoryID            string
	ReporterID            string
	AssigneeID            *string
	Summary               string
	Description           string
	Steps                 string
	AdditionalInformation string
	Status                string
	Resolution            string
	Visibility            string
	LegacyStatus          int64
	LegacyResolution      int64
	Severity              int64
	Priority              int64
	Reproducibility       int64
	Projection            int64
	Build                 string
	Version               string
	FixedInVersion        string
	TargetVersion         string
	Platform              string
	OS                    string
	OSBuild               string
	Sticky                bool
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// HistoryEvent is a legacy history row loaded as issue history, note
// activity or attachment activity.
type HistoryEvent struct {
	IssueID   string
	NoteID    *string
	ActorID   string
	EventType string
	CreatedAt time.Time
}

// Note is a transformed legacy note.
type Note struct {
	ID             string
	IssueID        string
	LegacyID       int64
	SourceInstance string
	AuthorID       string
	Body           string
	Visibility     string
	CreatedAt      time.Time
}

// Relationship is a directed legacy issue relationship.
type Relationship struct {
	SourceIssueID string
	TargetIssueID string
	Type          int64
}

// Monitor is an issue monitor.
type Monitor struct {
	IssueID string
	ActorID string
}

// Attachment is a database-stored legacy attachment with its bytes.
type Attachment struct {
	ID             string
	IssueID        string
	NoteID         *string
	UploaderID     string
	Filename       string
	MediaType      string
	Bytes          []byte
	SourceInstance string
	SourceFileID   string
}

// Ports are the typed import operations of Projects and Issues, wired by the
// composition root (EC-1). Each runs inside the loader's batch transaction.
type Ports interface {
	InsertActorAlias(ctx context.Context, tx pgx.Tx, legacyID int64, actorID string) error
	InsertProject(ctx context.Context, tx pgx.Tx, project Project) error
	InsertCategory(ctx context.Context, tx pgx.Tx, category Category) error
	InsertMembership(ctx context.Context, tx pgx.Tx, membership Membership) error
	InsertIssue(ctx context.Context, tx pgx.Tx, issue Issue) error
	InsertIssueHistory(ctx context.Context, tx pgx.Tx, event HistoryEvent) (int64, error)
	InsertNote(ctx context.Context, tx pgx.Tx, note Note) error
	InsertNoteActivity(ctx context.Context, tx pgx.Tx, event HistoryEvent) (int64, error)
	InsertAttachmentActivity(ctx context.Context, tx pgx.Tx, event HistoryEvent) (int64, error)
	InsertRelationship(ctx context.Context, tx pgx.Tx, relationship Relationship) error
	InsertMonitor(ctx context.Context, tx pgx.Tx, monitor Monitor) error
	InsertAttachment(ctx context.Context, tx pgx.Tx, attachment Attachment) error
}
