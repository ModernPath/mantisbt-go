package operations

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type CutoverReadiness struct {
	CanExpand          bool `json:"can_expand"`
	RuntimeReady       bool `json:"runtime_ready"`
	ExceptionCount     int  `json:"exception_count"`
}

// CanExpand evaluates CheckRuntime and unresolved migration_exceptions inside
// one RepeatableRead ReadOnly PostgreSQL snapshot (Epic 978).
func CanExpand(ctx context.Context, pool *pgxpool.Pool, expectedSchema string) (CutoverReadiness, error) {
	var res CutoverReadiness
	if pool == nil {
		return res, nil
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)

	if err := CheckRuntime(ctx, tx, expectedSchema); err != nil {
		return res, nil
	}
	res.RuntimeReady = true

	if err := tx.QueryRow(ctx, `SELECT count(*) FROM migration_exceptions`).Scan(&res.ExceptionCount); err != nil {
		return res, err
	}
	res.CanExpand = res.RuntimeReady && res.ExceptionCount == 0
	return res, nil
}
