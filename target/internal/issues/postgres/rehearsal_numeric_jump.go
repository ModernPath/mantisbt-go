package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

// LookupLegacyIssue resolves the global alias inside the same authorization
// relation as ordinary issue details. Queue selection supplies no scope.
func (r *IssueReader) LookupLegacyIssue(ctx context.Context, actor string, number int32) (issues.IssueLocation, error) {
	if actor == "" || number <= 0 {
		return issues.IssueLocation{}, issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.IssueLocation{}, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.IssueLocation{}, err
	}
	var location issues.IssueLocation
	err = tx.QueryRow(ctx, cte+`
		SELECT i.id::text, i.project_id::text
		FROM authorized_issues i
		WHERE i.legacy_issue_id=$4`, append(args, number)...).Scan(&location.IssueID, &location.ProjectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.IssueLocation{}, issues.ErrIssueUnavailable
	}
	if err != nil {
		return issues.IssueLocation{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.IssueLocation{}, err
	}
	return location, nil
}
