package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

type FilterStore struct {
	Pool             *pgxpool.Pool
	AuthorizeProject func(context.Context, pgx.Tx, string, string) (projects.Project, error)
}

// Permissions reads the current effective role for a scope after the caller
// has verified its project access. Invalid thresholds grant no capabilities.
func (s FilterStore) Permissions(ctx context.Context, actor, scope string) (reporting.FilterPermissions, error) {
	return filterPermissions(ctx, s.Pool, actor, scope)
}

const effectiveFilterPolicy = `
	SELECT COALESCE(m.role_level, g.role_level) AS role,
		COALESCE(p.persistent_threshold, 25) AS persistent,
		COALESCE(p.named_threshold, 25) AS named,
		COALESCE(p.summary_threshold, 70) AS summary
	FROM (SELECT $1::text AS actor, $2::text AS scope) request
	LEFT JOIN project_actor_roles g ON g.actor_id=request.actor
	LEFT JOIN project_members m ON m.actor_id=request.actor AND m.project_id=NULLIF(request.scope,'')::uuid
	LEFT JOIN workspace_filter_policies p ON p.scope=request.scope`

func filterPermissions(ctx context.Context, query filterQuery, actor, scope string) (reporting.FilterPermissions, error) {
	var permissions reporting.FilterPermissions
	err := query.QueryRow(ctx, `
		SELECT
			COALESCE(role IN (10,25,40,55,70) AND persistent IN (10,25,40,55,70) AND role >= persistent, false),
			COALESCE(role IN (10,25,40,55,70) AND named IN (10,25,40,55,70) AND role >= named, false),
			COALESCE(role IN (10,25,40,55,70) AND summary IN (10,25,40,55,70) AND role >= summary, false)
		FROM (`+effectiveFilterPolicy+`) effective`, actor, scope).
		Scan(&permissions.Persistent, &permissions.Named, &permissions.Summary)
	return permissions, err
}

type filterQuery interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func readFilter(row pgx.Row) (reporting.CompatibilityFilter, error) {
	var payload []byte
	if err := row.Scan(&payload); err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	var filter reporting.CompatibilityFilter
	if err := json.Unmarshal(payload, &filter); err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	if filter.Version != reporting.FilterVersion {
		return reporting.CompatibilityFilter{}, reporting.ErrFilterUnavailable
	}
	return filter, nil
}

func readWorking(ctx context.Context, query filterQuery, actor, scope string, fallback reporting.CompatibilityFilter) (reporting.CompatibilityFilter, error) {
	filter, err := readFilter(query.QueryRow(ctx, `SELECT filter FROM workspace_working_filters
		WHERE actor_id=$1 AND scope=$2`, actor, scope))
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, reporting.ErrFilterUnavailable) {
		return fallback, nil
	}
	return filter, err
}

func (s FilterStore) Working(ctx context.Context, actor, scope string, fallback reporting.CompatibilityFilter) (reporting.CompatibilityFilter, error) {
	return readWorking(ctx, s.Pool, actor, scope, fallback)
}

// UpdateWorking serializes the live read, merge and write for even a previously
// absent actor/scope row. Fixed snapshots intentionally bypass the live values.
func (s FilterStore) UpdateWorking(ctx context.Context, actor, scope string, fallback reporting.CompatibilityFilter, apply func(reporting.CompatibilityFilter) (reporting.CompatibilityFilter, error)) (reporting.CompatibilityFilter, error) {
	return s.writeWorking(ctx, actor, scope, func(tx pgx.Tx) (reporting.CompatibilityFilter, error) {
		permissions, err := filterPermissions(ctx, tx, actor, scope)
		if err != nil {
			return reporting.CompatibilityFilter{}, err
		}
		if !permissions.Persistent {
			return reporting.CompatibilityFilter{}, reporting.ErrFilterUnavailable
		}
		source, err := readWorking(ctx, tx, actor, scope, fallback)
		if err != nil {
			return reporting.CompatibilityFilter{}, err
		}
		return apply(source)
	})
}

// RestoreWorking reads both permissions and the named definition after taking
// the actor/scope write lock, using the same transaction that stores the result.
func (s FilterStore) RestoreWorking(ctx context.Context, actor, scope, key string) (reporting.CompatibilityFilter, error) {
	return s.writeWorking(ctx, actor, scope, func(tx pgx.Tx) (reporting.CompatibilityFilter, error) {
		return readNamed(ctx, tx, actor, scope, key, true)
	})
}

func (s FilterStore) writeWorking(ctx context.Context, actor, scope string, resolve func(pgx.Tx) (reporting.CompatibilityFilter, error)) (reporting.CompatibilityFilter, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1),hashtext($2))`, actor, scope); err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	if err := s.authorizeScope(ctx, tx, actor, scope); err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	filter, err := resolve(tx)
	if err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	payload, err := json.Marshal(filter)
	if err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_working_filters (actor_id, scope, filter)
		VALUES ($1,$2,$3::jsonb) ON CONFLICT (actor_id,scope)
		DO UPDATE SET filter=excluded.filter`, actor, scope, payload); err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	return filter, nil
}

func (s FilterStore) authorizeScope(ctx context.Context, tx pgx.Tx, actor, scope string) error {
	if scope == "" {
		return nil
	}
	if s.AuthorizeProject == nil {
		return projects.ErrUnavailable
	}
	_, err := s.AuthorizeProject(ctx, tx, actor, scope)
	return err
}

// Named resolves a temporary restore from one current snapshot before it can
// replace or publish a session key.
func (s FilterStore) Named(ctx context.Context, actor, scope, key string) (reporting.CompatibilityFilter, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeScope(ctx, tx, actor, scope); err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	filter, err := readNamed(ctx, tx, actor, scope, key, false)
	if err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	return filter, nil
}

func readNamed(ctx context.Context, query filterQuery, actor, scope, key string, persist bool) (reporting.CompatibilityFilter, error) {
	filter, err := readFilter(query.QueryRow(ctx, `
		SELECT saved.filter
		FROM workspace_named_filters saved
		CROSS JOIN (`+effectiveFilterPolicy+`) effective
		WHERE saved.id=$3::uuid AND saved.scope=$2 AND (saved.owner_id=$1 OR saved.is_public)
			AND role IN (10,25,40,55,70) AND named IN (10,25,40,55,70) AND role >= named
			AND (NOT $4::boolean OR (persistent IN (10,25,40,55,70) AND role >= persistent))`, actor, scope, key, persist))
	if errors.Is(err, pgx.ErrNoRows) {
		return reporting.CompatibilityFilter{}, reporting.ErrFilterUnavailable
	}
	return filter, err
}

// SaveNamed atomically validates permissions, enforces uniqueness, and inserts a private named view.
// SR-342-0
func (s FilterStore) SaveNamed(ctx context.Context, actor, scope, name string, filter reporting.CompatibilityFilter) (reporting.NamedView, error) {
	if s.Pool == nil {
		return reporting.NamedView{}, projects.ErrUnavailable
	}
	normalized, err := reporting.NormalizeNamedViewName(name)
	if err != nil {
		return reporting.NamedView{}, err
	}
	payload, err := json.Marshal(filter)
	if err != nil {
		return reporting.NamedView{}, err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return reporting.NamedView{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeScope(ctx, tx, actor, scope); err != nil {
		return reporting.NamedView{}, err
	}
	perms, err := filterPermissions(ctx, tx, actor, scope)
	if err != nil {
		return reporting.NamedView{}, err
	}
	if !perms.Named {
		return reporting.NamedView{}, reporting.ErrNamedViewForbidden
	}
	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO workspace_named_filters (owner_id, scope, name, is_public, filter)
		VALUES ($1, $2, $3, false, $4::jsonb)
		RETURNING id::text`, actor, scope, normalized, payload).Scan(&id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return reporting.NamedView{}, reporting.ErrNamedViewExists
		}
		return reporting.NamedView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return reporting.NamedView{}, err
	}
	return reporting.NamedView{
		ID:       id,
		OwnerID:  actor,
		Scope:    scope,
		Name:     normalized,
		IsPublic: false,
		Filter:   filter,
	}, nil
}

// ListNamed returns the actor's own private named views for the authorized scope on one snapshot.
// SR-342-0
func (s FilterStore) ListNamed(ctx context.Context, actor, scope string) ([]reporting.NamedView, error) {
	if s.Pool == nil {
		return nil, projects.ErrUnavailable
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := s.authorizeScope(ctx, tx, actor, scope); err != nil {
		return nil, err
	}
	perms, err := filterPermissions(ctx, tx, actor, scope)
	if err != nil {
		return nil, err
	}
	if !perms.Named {
		return nil, reporting.ErrNamedViewForbidden
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text, owner_id, scope, name, is_public, filter
		FROM workspace_named_filters
		WHERE owner_id = $1 AND scope = $2 AND NOT is_public
		ORDER BY name ASC, id ASC`, actor, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var views []reporting.NamedView
	for rows.Next() {
		var view reporting.NamedView
		var raw json.RawMessage
		if err := rows.Scan(&view.ID, &view.OwnerID, &view.Scope, &view.Name, &view.IsPublic, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &view.Filter); err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return views, nil
}
