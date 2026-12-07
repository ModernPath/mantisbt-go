package postgres

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/projects"
)

// MembershipStore manages durable project memberships and site roles in PostgreSQL.
// SR-359-0
type MembershipStore struct {
	pool       *pgxpool.Pool
	knownActor func(string) bool
}

// NewMembership constructs a PostgreSQL-backed membership service.
func NewMembership(pool *pgxpool.Pool, knownActor func(string) bool) *MembershipStore {
	return &MembershipStore{pool: pool, knownActor: knownActor}
}

func validProjectRole(r projects.Role) bool {
	switch r {
	case projects.Viewer, projects.Reporter, projects.Updater, projects.Developer, projects.Manager:
		return true
	default:
		return false
	}
}

// EffectiveSiteAuthority returns the durable site_roles grant if present, else fallback.
// SR-359-0
func (s *MembershipStore) EffectiveSiteAuthority(ctx context.Context, actorID string, fallback projects.SiteAuthority) (projects.SiteAuthority, error) {
	if s == nil || s.pool == nil {
		return fallback, nil
	}
	var durable string
	err := s.pool.QueryRow(ctx, `SELECT site_role FROM site_roles WHERE actor_id = $1`, actorID).Scan(&durable)
	if errors.Is(err, pgx.ErrNoRows) {
		return fallback, nil
	}
	if err != nil {
		return "", projects.ErrUnavailable
	}
	return projects.SiteAuthority(durable), nil
}

// SiteRoles returns all durable site_roles grants keyed by actor_id.
// SR-371-0
func (s *MembershipStore) SiteRoles(ctx context.Context) (map[string]string, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT actor_id, site_role FROM site_roles`)
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var actorID, role string
		if err := rows.Scan(&actorID, &role); err != nil {
			return nil, projects.ErrUnavailable
		}
		out[actorID] = role
	}
	return out, rows.Err()
}

func (s *MembershipStore) effectiveAuthorityTx(ctx context.Context, tx pgx.Tx, actorID string, fallback projects.SiteAuthority) (projects.SiteAuthority, error) {
	var durable string
	err := tx.QueryRow(ctx, `SELECT site_role FROM site_roles WHERE actor_id = $1`, actorID).Scan(&durable)
	if errors.Is(err, pgx.ErrNoRows) {
		return fallback, nil
	}
	if err != nil {
		return "", projects.ErrUnavailable
	}
	return projects.SiteAuthority(durable), nil
}

func (s *MembershipStore) actorAdminCeiling(ctx context.Context, tx pgx.Tx, actorID string, authority projects.SiteAuthority, projectID string) (projects.Role, bool, error) {
	var isPublic bool
	var localRole *int16
	err := tx.QueryRow(ctx, `
		SELECT p.is_public, pm.role_level
		FROM projects p
		LEFT JOIN project_members pm ON pm.project_id = p.id AND pm.actor_id = $1
		WHERE p.id = $2::uuid`, actorID, projectID).Scan(&isPublic, &localRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, projects.ErrAdminProjectNotFound
	}
	if err != nil {
		return 0, false, projects.ErrUnavailable
	}
	if authority == projects.SiteAuthorityAdministrator {
		return projects.Manager, true, nil
	}
	if localRole != nil {
		r := projects.Role(*localRole)
		if r >= projects.Manager {
			return r, true, nil
		}
		return 0, false, nil
	}
	if authority == projects.SiteAuthorityManager && isPublic {
		return projects.Manager, true, nil
	}
	return 0, false, nil
}

// ListRoster returns a bounded, deterministically ordered page of direct and inherited/site roles.
// SR-359-0
func (s *MembershipStore) ListRoster(ctx context.Context, actorID string, authority projects.SiteAuthority, projectID string, limit, offset int) (projects.RosterPage, error) {
	if s == nil || s.pool == nil {
		return projects.RosterPage{}, projects.ErrUnavailable
	}
	if !id.IsCanonical(projectID) {
		return projects.RosterPage{}, projects.ErrAdminProjectNotFound
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return projects.RosterPage{}, projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)

	effAuth, err := s.effectiveAuthorityTx(ctx, tx, actorID, authority)
	if err != nil {
		return projects.RosterPage{}, err
	}
	_, allowed, err := s.actorAdminCeiling(ctx, tx, actorID, effAuth, projectID)
	if err != nil {
		return projects.RosterPage{}, err
	}
	if !allowed {
		return projects.RosterPage{}, projects.ErrAdminProjectNotFound
	}

	var total int
	if err := tx.QueryRow(ctx, `
		WITH roster AS (
			SELECT actor_id FROM project_members WHERE project_id = $1::uuid
			UNION
			SELECT actor_id FROM project_actor_roles
			UNION
			SELECT actor_id FROM site_roles
		)
		SELECT COUNT(*) FROM roster`, projectID).Scan(&total); err != nil {
		return projects.RosterPage{}, projects.ErrUnavailable
	}

	rows, err := tx.Query(ctx, `
		WITH all_actors AS (
			SELECT actor_id FROM project_members WHERE project_id = $1::uuid
			UNION
			SELECT actor_id FROM project_actor_roles
			UNION
			SELECT actor_id FROM site_roles
		)
		SELECT a.actor_id,
			CASE
				WHEN sr.site_role = 'site_administrator' THEN 70
				WHEN pm.role_level IS NOT NULL THEN pm.role_level
				WHEN sr.site_role = 'site_manager' AND p.is_public THEN 70
				WHEN par.role_level IS NOT NULL THEN par.role_level
				ELSE 10
			END AS effective_role,
			CASE
				WHEN sr.site_role = 'site_administrator' THEN 'site_administrator'
				WHEN pm.role_level IS NOT NULL THEN 'direct'
				WHEN sr.site_role = 'site_manager' AND p.is_public THEN 'site_manager'
				ELSE 'global'
			END AS source
		FROM all_actors a
		JOIN projects p ON p.id = $1::uuid
		LEFT JOIN project_members pm ON pm.project_id = p.id AND pm.actor_id = a.actor_id
		LEFT JOIN project_actor_roles par ON par.actor_id = a.actor_id
		LEFT JOIN site_roles sr ON sr.actor_id = a.actor_id
		ORDER BY a.actor_id ASC
		LIMIT $2 OFFSET $3`, projectID, limit, offset)
	if err != nil {
		return projects.RosterPage{}, projects.ErrUnavailable
	}
	defer rows.Close()

	var entries []projects.RosterEntry
	for rows.Next() {
		var e projects.RosterEntry
		if err := rows.Scan(&e.ActorID, &e.Role, &e.Source); err != nil {
			return projects.RosterPage{}, projects.ErrUnavailable
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return projects.RosterPage{}, projects.ErrUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return projects.RosterPage{}, projects.ErrUnavailable
	}
	return projects.RosterPage{Entries: entries, Total: total, Limit: limit, Offset: offset}, nil
}

// GrantMember atomically upserts a direct project role up to the acting manager's ceiling.
// SR-359-0
func (s *MembershipStore) GrantMember(ctx context.Context, actorID string, authority projects.SiteAuthority, projectID, targetActorID string, role projects.Role) error {
	if s == nil || s.pool == nil {
		return projects.ErrUnavailable
	}
	if !id.IsCanonical(projectID) {
		return projects.ErrAdminProjectNotFound
	}
	targetActorID = strings.TrimSpace(targetActorID)
	if targetActorID == "" || (s.knownActor != nil && !s.knownActor(targetActorID)) {
		return projects.ErrUnknownActor
	}
	if !validProjectRole(role) {
		return projects.ErrRoleCeiling
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)

	effAuth, err := s.effectiveAuthorityTx(ctx, tx, actorID, authority)
	if err != nil {
		return err
	}
	ceiling, allowed, err := s.actorAdminCeiling(ctx, tx, actorID, effAuth, projectID)
	if err != nil {
		return err
	}
	if !allowed {
		return projects.ErrAdminProjectNotFound
	}
	if role > ceiling {
		return projects.ErrRoleCeiling
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO project_members (project_id, actor_id, role_level)
		VALUES ($1::uuid, $2, $3)
		ON CONFLICT (project_id, actor_id) DO UPDATE SET role_level = EXCLUDED.role_level`,
		projectID, targetActorID, int16(role)); err != nil {
		return projects.ErrUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return projects.ErrUnavailable
	}
	return nil
}

// RevokeMember atomically deletes a direct project_members row.
// SR-359-0
func (s *MembershipStore) RevokeMember(ctx context.Context, actorID string, authority projects.SiteAuthority, projectID, targetActorID string) error {
	if s == nil || s.pool == nil {
		return projects.ErrUnavailable
	}
	if !id.IsCanonical(projectID) {
		return projects.ErrAdminProjectNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)

	effAuth, err := s.effectiveAuthorityTx(ctx, tx, actorID, authority)
	if err != nil {
		return err
	}
	_, allowed, err := s.actorAdminCeiling(ctx, tx, actorID, effAuth, projectID)
	if err != nil {
		return err
	}
	if !allowed {
		return projects.ErrAdminProjectNotFound
	}

	if _, err := tx.Exec(ctx, `DELETE FROM project_members WHERE project_id = $1::uuid AND actor_id = $2`, projectID, targetActorID); err != nil {
		return projects.ErrUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return projects.ErrUnavailable
	}
	return nil
}
