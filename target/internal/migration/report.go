package migration

import (
	"context"
	"io"

	"github.com/jackc/pgx/v5"
)

// GroupCount is one entity group's outcome against its manifest count.
type GroupCount struct {
	Group     string `json:"group"`
	Manifest  int    `json:"manifest"`
	Loaded    int    `json:"loaded"`
	Held      int    `json:"held"`
	Changed   int    `json:"changed_after_load"`
	NotLoaded int    `json:"not_loaded"`
}

// ExceptionRecord is one recorded exception.
type ExceptionRecord struct {
	Group  string `json:"group"`
	Key    string `json:"key"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// Report counts source rows by outcome.
type Report struct {
	SourceInstance string            `json:"source_instance"`
	LastRunStatus  string            `json:"last_run_status"`
	Groups         []GroupCount      `json:"groups"`
	CategoryCopies int               `json:"category_copies"`
	Exceptions     []ExceptionRecord `json:"exceptions"`
}

// BuildReport is a stub.
func BuildReport(ctx context.Context, conn *pgx.Conn, manifest Manifest) (Report, error) {
	return Report{}, ErrNotImplemented
}

// WriteText is a stub.
func (r Report) WriteText(out io.Writer) {}
