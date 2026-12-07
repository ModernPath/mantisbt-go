package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/triage"
)

var _ triage.RunAccess = (*Catalogue)(nil)

// Source resolves the current authorized source and its revision without ranking candidates.
func (r *Catalogue) Source(ctx context.Context, actor, issueID string) (triage.IssueRef, error) {
	if actor == "" || !issues.ValidID(issueID) {
		return triage.IssueRef{}, triage.ErrUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return triage.IssueRef{}, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.authorizer.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return triage.IssueRef{}, err
	}
	evidence, err := readTriageSource(ctx, tx, cte, args, issueID)
	if err != nil {
		return triage.IssueRef{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return triage.IssueRef{}, err
	}
	return evidence.Ref, nil
}
