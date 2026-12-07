package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

// The Inspector and Issue API share the authenticated content route's projection.
func readAttachmentSummaries(ctx context.Context, tx pgx.Tx, cte string, args []any) ([]issues.AttachmentSummary, error) {
	rows, err := tx.Query(ctx, cte+`SELECT file.id::text, file.filename, file.media_type, file.byte_count`+
		visibleIssueAttachments+` ORDER BY file.filename, file.id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (issues.AttachmentSummary, error) {
		var summary issues.AttachmentSummary
		err := row.Scan(&summary.ID, &summary.Filename, &summary.MediaType, &summary.ByteCount)
		return summary, err
	})
}
