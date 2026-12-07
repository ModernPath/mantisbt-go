package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrImportConflict marks an imported project row whose legacy number, name
// or identity a Go row already holds. Epic 974, SR-380 c:b0d71277
var ErrImportConflict = errors.New("a project row already holds this legacy identity")

// Importer writes imported Projects rows inside the caller's transaction.
// It is the Projects side of the Migration import ports (EC-1).
type Importer struct{}

// ImportedProject is one transformed legacy project.
type ImportedProject struct {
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

// ImportedCategory is a category owned by one project.
type ImportedCategory struct {
	ID             string
	ProjectID      string
	Name           string
	Enabled        bool
	DefaultHandler *string
}

// InsertProject writes a project with its parent and reporting defaults.
// SR-379 c:5774cc0e
func (Importer) InsertProject(ctx context.Context, tx pgx.Tx, project ImportedProject) error {
	return errors.New("not implemented")
}

// InsertCategory writes a category row for one project.
func (Importer) InsertCategory(ctx context.Context, tx pgx.Tx, category ImportedCategory) error {
	return errors.New("not implemented")
}

// InsertMembership writes a project membership with its role level.
func (Importer) InsertMembership(ctx context.Context, tx pgx.Tx, projectID, actorID string, roleLevel int16) error {
	return errors.New("not implemented")
}
