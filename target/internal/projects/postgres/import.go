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
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id=$1::uuid OR legacy_project_id=$2 OR name=$3)`,
		project.ID, project.LegacyID, project.Name).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return ErrImportConflict
	}
	_, err := tx.Exec(ctx, `INSERT INTO projects (id, name, enabled, is_public, legacy_project_id, parent_project_id,
		initial_status, initial_resolution, initial_visibility) VALUES ($1::uuid, $2, $3, $4, $5, $6::uuid, $7, $8, $9)`,
		project.ID, project.Name, project.Enabled, project.Public, project.LegacyID, project.ParentID,
		project.InitialStatus, project.InitialResolution, project.InitialVisibility)
	return err
}

// InsertCategory writes a category row for one project.
func (Importer) InsertCategory(ctx context.Context, tx pgx.Tx, category ImportedCategory) error {
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_categories WHERE id=$1::uuid)`, category.ID).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return ErrImportConflict
	}
	_, err := tx.Exec(ctx, `INSERT INTO project_categories (id, project_id, name, enabled, default_handler_id)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5)`, category.ID, category.ProjectID, category.Name, category.Enabled, category.DefaultHandler)
	return err
}

// InsertMembership writes a project membership with its role level.
func (Importer) InsertMembership(ctx context.Context, tx pgx.Tx, projectID, actorID string, roleLevel int16) error {
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_members WHERE project_id=$1::uuid AND actor_id=$2)`,
		projectID, actorID).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return ErrImportConflict
	}
	_, err := tx.Exec(ctx, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1::uuid, $2, $3)`,
		projectID, actorID, roleLevel)
	return err
}
