package operations

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// StoreStatus is the outcome of counting one store.
type StoreStatus string

const (
	StoreCounted  StoreStatus = "counted"
	StoreFailed   StoreStatus = "failed"
	StoreTimedOut StoreStatus = "timed out"
)

// StoreCount is the record count of one listed store.
type StoreCount struct {
	Store  string
	Count  int64
	Status StoreStatus
}

// CountReport lists every store of the readiness list and the migration ledger.
type CountReport struct {
	Stores []StoreCount
}

// Complete reports whether every listed store was counted.
// UR-296-0 c:90176aff
func (r CountReport) Complete() bool {
	for _, store := range r.Stores {
		if store.Status != StoreCounted {
			return false
		}
	}
	return len(r.Stores) > 0
}

// CountedStores lists the application stores of the startup readiness list and
// the migration ledger in report order; no other table is counted.
// SR-357-0 c:15bfc229
func CountedStores() []string {
	return append(slices.Clone(requiredStores), ledgerName)
}

// CountStores counts every listed store in one repeatable-read, read-only
// transaction. The counts limit starts before the connection is acquired.
// SR-357-0 c:15bfc229 c:5892dc0f
func (d Deployment) CountStores(ctx context.Context) CountReport {
	stores := CountedStores()
	report := CountReport{Stores: make([]StoreCount, len(stores))}
	for i, store := range stores {
		report.Stores[i] = StoreCount{Store: store, Status: StoreFailed}
	}
	ctx, cancel := context.WithTimeout(ctx, d.countsLimit())
	defer cancel()
	timeOutFrom := func(i int) CountReport {
		for ; i < len(report.Stores); i++ {
			report.Stores[i].Status = StoreTimedOut
		}
		return report
	}
	if d.Connect == nil && (ValidateSchemaName(d.Schema) != nil || validateDatabaseURL(d.DatabaseURL, d.Schema) != nil) {
		return report
	}
	db, release, err := d.connect(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return timeOutFrom(0)
		}
		return report
	}
	defer release()
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		if ctx.Err() != nil {
			return timeOutFrom(0)
		}
		return report
	}
	defer tx.Rollback(context.Background())
	for i, store := range stores {
		if ctx.Err() != nil {
			return timeOutFrom(i)
		}
		// A savepoint keeps the snapshot usable after a store fails.
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return timeOutFrom(i)
			}
			continue
		}
		var count int64
		err = savepoint.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{d.Schema, store}.Sanitize()).Scan(&count)
		if err != nil {
			if ctx.Err() != nil {
				return timeOutFrom(i)
			}
			// SR-357-0 c:5892dc0f a missing or unreadable store fails by name.
			_ = savepoint.Rollback(ctx)
			continue
		}
		if err := savepoint.Commit(ctx); err != nil {
			if ctx.Err() != nil {
				return timeOutFrom(i)
			}
			continue
		}
		report.Stores[i] = StoreCount{Store: store, Count: count, Status: StoreCounted}
		if d.afterCount != nil {
			d.afterCount(store)
		}
	}
	return report
}

// countsLimit is the 10-second limit of one counts report (an assumption of
// the Epic's planning context).
func (d Deployment) countsLimit() time.Duration {
	if d.CountsLimit > 0 {
		return d.CountsLimit
	}
	return 10 * time.Second
}
