package operations

import (
	"context"
	"time"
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
func (r CountReport) Complete() bool {
	return false
}

// CountedStores lists the application stores and the migration ledger in report order.
func CountedStores() []string {
	return nil
}

// CountStores counts every listed store in one repeatable-read, read-only transaction.
func (d Deployment) CountStores(ctx context.Context) CountReport {
	return CountReport{}
}

func (d Deployment) countsLimit() time.Duration {
	return 0
}
