package migration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

const (
	// DefaultBatchRows bounds one committed batch.
	DefaultBatchRows = 500
	// DefaultBatchBytes bounds the attachment bytes of one batch (64 MiB).
	DefaultBatchBytes = 64 << 20
)

// LoadOptions configure one load.
type LoadOptions struct {
	Schema      string
	BatchRows   int
	BatchBytes  int64
	AfterCommit func(sequence int, group, lastKey string) error
}

// LoadResult describes a finished load.
type LoadResult struct {
	RunID       string
	ResumedFrom string
	Batches     int
}

// ErrRefused marks a load that stopped before writing anything.
var ErrRefused = errors.New("load refused")

// ErrNotImplemented is the stub refusal before Epic 974's loader lands.
var ErrNotImplemented = errors.New("not implemented")

// ActorMap maps a legacy account number to a Go actor ID.
type ActorMap map[int64]string

// Load is a stub.
func Load(ctx context.Context, conn *pgx.Conn, bundle Bundle, actors ActorMap, ports Ports, options LoadOptions) (LoadResult, error) {
	return LoadResult{}, ErrNotImplemented
}
