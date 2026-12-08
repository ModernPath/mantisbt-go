package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

// IntegrationNamedFilter is the repository projection of a saved filter row
// offered to integration clients for a project scope.
type IntegrationNamedFilter struct {
	ID      string
	Name    string
	Public  bool
	OwnerID string
}

// IntegrationIssueSummary is the repository projection of one issue returned
// by an integration saved-filter search.
type IntegrationIssueSummary struct {
	ID          string
	Summary     string
	Status      string
	ProjectID   string
	ProjectName string
}

// IntegrationSearchReader lists and executes saved filters for the native API
// inside a single repeatable-read snapshot.
type IntegrationSearchReader struct {
	pool     *pgxpool.Pool
	access   QueueAccess
	provider CompatibilityProvider
	// AfterFilterRead, when set, runs inside the snapshot after the filter is
	// read; tests commit a concurrent issue there (SR-394 c:b2242588).
	AfterFilterRead func(context.Context)
}

func NewIntegrationSearch(pool *pgxpool.Pool, access QueueAccess, provider CompatibilityProvider) *IntegrationSearchReader {
	return &IntegrationSearchReader{pool: pool, access: access, provider: provider}
}

// ListIntegrationFilters returns saved filters of projectID's scope or the
// global scope (”) owned by actorID or public, ordered by name then id, or
// an empty slice when actorID's effective role is below the project's
// named-filter threshold (SR-390-0).
func (r *IntegrationSearchReader) ListIntegrationFilters(ctx context.Context, actorID, projectID string) ([]IntegrationNamedFilter, error) {
	if !id.IsCanonical(projectID) || r.access.Project == nil {
		return nil, projects.ErrUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	if _, err := r.access.Project(ctx, tx, actorID, projectID); err != nil {
		return nil, err
	}
	permissions, err := filterPermissions(ctx, tx, actorID, projectID)
	if err != nil {
		return nil, err
	}
	if !permissions.Named {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text, name, is_public, owner_id
		FROM workspace_named_filters
		WHERE scope IN ($2, '') AND (owner_id=$1 OR is_public)
		ORDER BY name ASC, id ASC`, actorID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var filters []IntegrationNamedFilter
	for rows.Next() {
		var f IntegrationNamedFilter
		if err := rows.Scan(&f.ID, &f.Name, &f.Public, &f.OwnerID); err != nil {
			return nil, err
		}
		filters = append(filters, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return filters, nil
}

// SearchIntegrationFilter resolves a saved filter for projectID under the
// project's named-filter threshold, falls back to the project's default filter
// when stored JSON is unsupported, and returns one ascending-ID page of
// authorized issues plus whether another page exists (SR-394-0).
func (r *IntegrationSearchReader) SearchIntegrationFilter(ctx context.Context, actorID, projectID, filterID string, page, perPage int) ([]IntegrationIssueSummary, bool, error) {
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = 50
	}
	if !id.IsCanonical(projectID) || r.access.Project == nil || r.access.List == nil {
		return nil, false, projects.ErrUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)

	if _, err := r.access.Project(ctx, tx, actorID, projectID); err != nil {
		return nil, false, err
	}
	if !id.IsCanonical(filterID) {
		return nil, false, reporting.ErrFilterUnavailable
	}

	var payload []byte
	err = tx.QueryRow(ctx, `
		SELECT saved.filter
		FROM workspace_named_filters saved
		CROSS JOIN (`+effectiveFilterPolicy+`) effective
		WHERE saved.id=$3::uuid
			AND saved.scope IN ($2, '')
			AND (saved.owner_id=$1 OR saved.is_public)
			AND role IN (10,25,40,55,70)
			AND named IN (10,25,40,55,70)
			AND role >= named`, actorID, projectID, filterID).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, reporting.ErrFilterUnavailable
	}
	if err != nil {
		return nil, false, err
	}

	if r.AfterFilterRead != nil {
		r.AfterFilterRead(ctx)
	}
	// SR-394 c:9fce5ba4 unsupported saved data searches with the project's default filter.
	filter := r.provider.Config.Defaults(false)
	var decoded reporting.CompatibilityFilter
	if json.Unmarshal(payload, &decoded) == nil && decoded.Version == reporting.FilterVersion {
		filter = decoded
	}

	cte, args, err := r.access.List(ctx, tx, actorID, projectID)
	if err != nil {
		return nil, false, err
	}
	zone := r.provider.Config.Location
	if zone == nil {
		zone = time.UTC
	}
	where, predArgs := buildCompatibilityPredicate(filter, projectID, len(args)+1, r.provider.VisibleNotes, r.provider.TagDelimiter, zone, r.provider.Plugins)
	args = append(args, predArgs...)

	sources := queueSources
	if where != "" {
		sources += " WHERE " + where
	}
	limitBind := fmt.Sprintf("$%d", len(args)+1)
	offsetBind := fmt.Sprintf("$%d", len(args)+2)
	// SR-393 c:42d792ad a page past the end is empty: the offset saturates instead of overflowing.
	offset := int64(math.MaxInt64)
	if int64(page-1) <= math.MaxInt64/int64(perPage) {
		offset = int64(page-1) * int64(perPage)
	}
	args = append(args, int64(perPage)+1, offset)

	rows, err := tx.Query(ctx, cte+`
		SELECT i.id::text, i.summary, i.status, i.project_id::text, COALESCE(p.name,'')`+sources+`
		ORDER BY i.id ASC LIMIT `+limitBind+` OFFSET `+offsetBind, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	var items []IntegrationIssueSummary
	for rows.Next() {
		var item IntegrationIssueSummary
		if err := rows.Scan(&item.ID, &item.Summary, &item.Status, &item.ProjectID, &item.ProjectName); err != nil {
			return nil, false, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	hasNext := len(items) > perPage
	if hasNext {
		items = items[:perPage]
	}
	return items, hasNext, nil
}
