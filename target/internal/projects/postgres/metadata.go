package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/projects"
)

// MetadataStore implements projects.MetadataService on PostgreSQL.
// SR-370-0
type MetadataStore struct {
	pool *pgxpool.Pool
}

func NewMetadata(pool *pgxpool.Pool) *MetadataStore {
	return &MetadataStore{pool: pool}
}

func clampLimitOffset(limit, offset int) (int, int) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func (s *MetadataStore) authorizeProjectAdmin(ctx context.Context, tx pgx.Tx, actorID string, auth projects.SiteAuthority, projectID string) error {
	if !id.IsCanonical(projectID) {
		return projects.ErrAdminProjectNotFound
	}
	ms := &MembershipStore{pool: s.pool}
	eff, err := ms.effectiveAuthorityTx(ctx, tx, actorID, auth)
	if err != nil {
		return err
	}
	_, allowed, err := ms.actorAdminCeiling(ctx, tx, actorID, eff, projectID)
	if err != nil {
		return err
	}
	if !allowed {
		return projects.ErrAdminProjectNotFound
	}
	return nil
}

func (s *MetadataStore) authorizeSiteAdmin(ctx context.Context, tx pgx.Tx, actorID string, auth projects.SiteAuthority) error {
	ms := &MembershipStore{pool: s.pool}
	eff, err := ms.effectiveAuthorityTx(ctx, tx, actorID, auth)
	if err != nil {
		return err
	}
	if eff != projects.SiteAuthorityAdministrator {
		return projects.ErrAdminProjectNotFound
	}
	return nil
}

func (s *MetadataStore) ListCategories(ctx context.Context, actorID string, auth projects.SiteAuthority, projectID string, limit, offset int) ([]projects.CategoryItem, error) {
	limit, offset = clampLimitOffset(limit, offset)
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeProjectAdmin(ctx, tx, actorID, auth, projectID); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text, name, enabled FROM project_categories WHERE project_id = $1::uuid ORDER BY name ASC, id ASC LIMIT $2 OFFSET $3`, projectID, limit, offset)
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[projects.CategoryItem])
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	return items, tx.Commit(ctx)
}

func (s *MetadataStore) CreateCategory(ctx context.Context, actorID string, auth projects.SiteAuthority, projectID, rawName string) (projects.CategoryItem, error) {
	name, err := projects.NormalizeMetadataName(rawName)
	if err != nil {
		return projects.CategoryItem{}, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.CategoryItem{}, projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeProjectAdmin(ctx, tx, actorID, auth, projectID); err != nil {
		return projects.CategoryItem{}, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1 || ':' || $2))`, projectID, name); err != nil {
		return projects.CategoryItem{}, projects.ErrUnavailable
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_categories WHERE project_id = $1::uuid AND name = $2)`, projectID, name).Scan(&exists); err != nil {
		return projects.CategoryItem{}, projects.ErrUnavailable
	}
	if exists {
		return projects.CategoryItem{}, projects.ErrDuplicateMetadata
	}
	var cid string
	err = tx.QueryRow(ctx, `INSERT INTO project_categories (id, project_id, name, enabled) VALUES (gen_random_uuid(), $1::uuid, $2, true) RETURNING id::text`, projectID, name).Scan(&cid)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return projects.CategoryItem{}, projects.ErrDuplicateMetadata
		}
		return projects.CategoryItem{}, projects.ErrUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return projects.CategoryItem{}, projects.ErrUnavailable
	}
	return projects.CategoryItem{ID: cid, Name: name, Enabled: true}, nil
}

func (s *MetadataStore) RenameCategory(ctx context.Context, actorID string, auth projects.SiteAuthority, projectID, categoryID, rawName string) error {
	if !id.IsCanonical(categoryID) {
		return projects.ErrAdminProjectNotFound
	}
	name, err := projects.NormalizeMetadataName(rawName)
	if err != nil {
		return err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeProjectAdmin(ctx, tx, actorID, auth, projectID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1 || ':' || $2))`, projectID, name); err != nil {
		return projects.ErrUnavailable
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_categories WHERE project_id = $1::uuid AND name = $2 AND id <> $3::uuid)`, projectID, name, categoryID).Scan(&exists); err != nil {
		return projects.ErrUnavailable
	}
	if exists {
		return projects.ErrDuplicateMetadata
	}
	tag, err := tx.Exec(ctx, `UPDATE project_categories SET name = $3 WHERE project_id = $1::uuid AND id = $2::uuid`, projectID, categoryID, name)
	if err != nil {
		return projects.ErrUnavailable
	}
	if tag.RowsAffected() == 0 {
		return projects.ErrAdminProjectNotFound
	}
	return tx.Commit(ctx)
}

func (s *MetadataStore) RetireCategory(ctx context.Context, actorID string, auth projects.SiteAuthority, projectID, categoryID string) error {
	if !id.IsCanonical(categoryID) {
		return projects.ErrAdminProjectNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeProjectAdmin(ctx, tx, actorID, auth, projectID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE project_categories SET enabled = false WHERE project_id = $1::uuid AND id = $2::uuid`, projectID, categoryID)
	if err != nil {
		return projects.ErrUnavailable
	}
	if tag.RowsAffected() == 0 {
		return projects.ErrAdminProjectNotFound
	}
	return tx.Commit(ctx)
}

func (s *MetadataStore) ListVersions(ctx context.Context, actorID string, auth projects.SiteAuthority, projectID string, limit, offset int) ([]projects.VersionItem, error) {
	limit, offset = clampLimitOffset(limit, offset)
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeProjectAdmin(ctx, tx, actorID, auth, projectID); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text, name, released, retired FROM project_versions WHERE project_id = $1::uuid ORDER BY name ASC, id ASC LIMIT $2 OFFSET $3`, projectID, limit, offset)
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[projects.VersionItem])
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	return items, tx.Commit(ctx)
}

func (s *MetadataStore) CreateVersion(ctx context.Context, actorID string, auth projects.SiteAuthority, projectID, rawName string, released bool) (projects.VersionItem, error) {
	name, err := projects.NormalizeMetadataName(rawName)
	if err != nil {
		return projects.VersionItem{}, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.VersionItem{}, projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeProjectAdmin(ctx, tx, actorID, auth, projectID); err != nil {
		return projects.VersionItem{}, err
	}
	var vid string
	err = tx.QueryRow(ctx, `INSERT INTO project_versions (project_id, name, released, retired) VALUES ($1::uuid, $2, $3, false) RETURNING id::text`, projectID, name, released).Scan(&vid)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return projects.VersionItem{}, projects.ErrDuplicateMetadata
		}
		return projects.VersionItem{}, projects.ErrUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return projects.VersionItem{}, projects.ErrUnavailable
	}
	return projects.VersionItem{ID: vid, Name: name, Released: released, Retired: false}, nil
}

func (s *MetadataStore) RenameVersion(ctx context.Context, actorID string, auth projects.SiteAuthority, projectID, versionID, rawName string) error {
	if !id.IsCanonical(versionID) {
		return projects.ErrAdminProjectNotFound
	}
	name, err := projects.NormalizeMetadataName(rawName)
	if err != nil {
		return err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeProjectAdmin(ctx, tx, actorID, auth, projectID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE project_versions SET name = $3 WHERE project_id = $1::uuid AND id = $2::uuid`, projectID, versionID, name)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return projects.ErrDuplicateMetadata
		}
		return projects.ErrUnavailable
	}
	if tag.RowsAffected() == 0 {
		return projects.ErrAdminProjectNotFound
	}
	return tx.Commit(ctx)
}

func (s *MetadataStore) RetireVersion(ctx context.Context, actorID string, auth projects.SiteAuthority, projectID, versionID string) error {
	if !id.IsCanonical(versionID) {
		return projects.ErrAdminProjectNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeProjectAdmin(ctx, tx, actorID, auth, projectID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE project_versions SET retired = true WHERE project_id = $1::uuid AND id = $2::uuid`, projectID, versionID)
	if err != nil {
		return projects.ErrUnavailable
	}
	if tag.RowsAffected() == 0 {
		return projects.ErrAdminProjectNotFound
	}
	return tx.Commit(ctx)
}

func (s *MetadataStore) ListProjectFields(ctx context.Context, actorID string, auth projects.SiteAuthority, projectID string, limit, offset int) ([]projects.CustomFieldItem, error) {
	limit, offset = clampLimitOffset(limit, offset)
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeProjectAdmin(ctx, tx, actorID, auth, projectID); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		SELECT cf.id::text, cf.name, cf.field_type, cf.retired, pcf.sequence
		FROM project_custom_fields pcf
		JOIN custom_fields cf ON cf.id = pcf.field_id
		WHERE pcf.project_id = $1::uuid
		ORDER BY pcf.sequence ASC, cf.name ASC
		LIMIT $2 OFFSET $3`, projectID, limit, offset)
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[projects.CustomFieldItem])
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	return items, tx.Commit(ctx)
}

func (s *MetadataStore) CreateCustomField(ctx context.Context, actorID string, auth projects.SiteAuthority, rawName, fieldType string) (projects.CustomFieldItem, error) {
	name, err := projects.NormalizeMetadataName(rawName)
	if err != nil {
		return projects.CustomFieldItem{}, err
	}
	switch fieldType {
	case "string", "numeric", "enum":
	default:
		return projects.CustomFieldItem{}, projects.ErrMetadataInvalid
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.CustomFieldItem{}, projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeSiteAdmin(ctx, tx, actorID, auth); err != nil {
		return projects.CustomFieldItem{}, err
	}
	var fid string
	err = tx.QueryRow(ctx, `INSERT INTO custom_fields (name, field_type, retired) VALUES ($1, $2, false) RETURNING id::text`, name, fieldType).Scan(&fid)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return projects.CustomFieldItem{}, projects.ErrDuplicateMetadata
		}
		return projects.CustomFieldItem{}, projects.ErrUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return projects.CustomFieldItem{}, projects.ErrUnavailable
	}
	return projects.CustomFieldItem{ID: fid, Name: name, FieldType: fieldType}, nil
}

func (s *MetadataStore) LinkCustomField(ctx context.Context, actorID string, auth projects.SiteAuthority, projectID, fieldID string, sequence int) error {
	if !id.IsCanonical(fieldID) {
		return projects.ErrAdminProjectNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeProjectAdmin(ctx, tx, actorID, auth, projectID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO project_custom_fields (project_id, field_id, sequence)
		VALUES ($1::uuid, $2::uuid, $3)
		ON CONFLICT (project_id, field_id) DO UPDATE SET sequence = EXCLUDED.sequence`, projectID, fieldID, sequence); err != nil {
		return projects.ErrUnavailable
	}
	return tx.Commit(ctx)
}

func (s *MetadataStore) UnlinkCustomField(ctx context.Context, actorID string, auth projects.SiteAuthority, projectID, fieldID string) error {
	if !id.IsCanonical(fieldID) {
		return projects.ErrAdminProjectNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeProjectAdmin(ctx, tx, actorID, auth, projectID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM project_custom_fields WHERE project_id = $1::uuid AND field_id = $2::uuid`, projectID, fieldID); err != nil {
		return projects.ErrUnavailable
	}
	return tx.Commit(ctx)
}

func (s *MetadataStore) hasStoredCustomFieldValues(ctx context.Context, tx pgx.Tx, fieldID string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM issue_custom_field_values WHERE field_id = $1::uuid
		)`, fieldID).Scan(&exists)
	return exists, err
}

func (s *MetadataStore) UpdateCustomFieldType(ctx context.Context, actorID string, auth projects.SiteAuthority, fieldID, newType string) error {
	if !id.IsCanonical(fieldID) {
		return projects.ErrAdminProjectNotFound
	}
	switch newType {
	case "string", "numeric", "enum":
	default:
		return projects.ErrMetadataInvalid
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeSiteAdmin(ctx, tx, actorID, auth); err != nil {
		return err
	}
	var currentType string
	if err := tx.QueryRow(ctx, `SELECT field_type FROM custom_fields WHERE id = $1::uuid`, fieldID).Scan(&currentType); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return projects.ErrAdminProjectNotFound
		}
		return projects.ErrUnavailable
	}
	if currentType != newType {
		hasValues, err := s.hasStoredCustomFieldValues(ctx, tx, fieldID)
		if err != nil {
			return projects.ErrUnavailable
		}
		if hasValues {
			return projects.ErrMetadataConflict
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE custom_fields SET field_type = $2 WHERE id = $1::uuid`, fieldID, newType); err != nil {
		return projects.ErrUnavailable
	}
	return tx.Commit(ctx)
}

func (s *MetadataStore) DeleteCustomField(ctx context.Context, actorID string, auth projects.SiteAuthority, fieldID string) error {
	if !id.IsCanonical(fieldID) {
		return projects.ErrAdminProjectNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeSiteAdmin(ctx, tx, actorID, auth); err != nil {
		return err
	}
	hasValues, err := s.hasStoredCustomFieldValues(ctx, tx, fieldID)
	if err != nil {
		return projects.ErrUnavailable
	}
	if hasValues {
		return projects.ErrMetadataConflict
	}
	if _, err := tx.Exec(ctx, `DELETE FROM project_custom_fields WHERE field_id = $1::uuid`, fieldID); err != nil {
		return projects.ErrUnavailable
	}
	tag, err := tx.Exec(ctx, `DELETE FROM custom_fields WHERE id = $1::uuid`, fieldID)
	if err != nil {
		return projects.ErrUnavailable
	}
	if tag.RowsAffected() == 0 {
		return projects.ErrAdminProjectNotFound
	}
	return tx.Commit(ctx)
}

func (s *MetadataStore) RetireCustomField(ctx context.Context, actorID string, auth projects.SiteAuthority, fieldID string) error {
	if !id.IsCanonical(fieldID) {
		return projects.ErrAdminProjectNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeSiteAdmin(ctx, tx, actorID, auth); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE custom_fields SET retired = true WHERE id = $1::uuid`, fieldID)
	if err != nil {
		return projects.ErrUnavailable
	}
	if tag.RowsAffected() == 0 {
		return projects.ErrAdminProjectNotFound
	}
	return tx.Commit(ctx)
}
