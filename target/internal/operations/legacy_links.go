package operations

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrLegacyAliasNotFound = errors.New("legacy alias not found")

// LegacyLinkStore resolves legacy integer MantisBT IDs to canonical Go UUIDs
// inside a single RepeatableRead ReadOnly PostgreSQL snapshot (Epic 976).
type LegacyLinkStore struct {
	pool *pgxpool.Pool
}

func NewLegacyLinkStore(pool *pgxpool.Pool) *LegacyLinkStore {
	return &LegacyLinkStore{pool: pool}
}

func (s *LegacyLinkStore) ResolveIssueID(ctx context.Context, legacyID int64) (string, error) {
	if legacyID <= 0 {
		return "", ErrLegacyAliasNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var id string
	err = tx.QueryRow(ctx, `SELECT id::text FROM issues WHERE legacy_issue_id=$1`, legacyID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrLegacyAliasNotFound
	}
	return id, err
}

func (s *LegacyLinkStore) ResolveProjectID(ctx context.Context, legacyID int64) (string, error) {
	if legacyID <= 0 {
		return "", ErrLegacyAliasNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var id string
	err = tx.QueryRow(ctx, `SELECT id::text FROM projects WHERE legacy_project_id=$1`, legacyID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrLegacyAliasNotFound
	}
	return id, err
}

func (s *LegacyLinkStore) ResolveAttachment(ctx context.Context, legacyFileID int64) (string, string, error) {
	if legacyFileID <= 0 {
		return "", "", ErrLegacyAliasNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback(ctx)
	var issueID, attID string
	err = tx.QueryRow(ctx, `
		SELECT ia.issue_id::text, ia.id::text
		FROM migration_key_map m
		JOIN issue_attachments ia ON ia.id::text = m.target_id
		WHERE m.entity_group='attachments' AND m.source_key=$1
		LIMIT 1`, strconv.FormatInt(legacyFileID, 10)).Scan(&issueID, &attID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrLegacyAliasNotFound
	}
	return issueID, attID, err
}
