package app

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// IssueMovePolicies adapts *projectpostgres.Reader to issues.IssueMovePolicies
// without introducing a package import cycle between projects and issues.
type IssueMovePolicies struct {
	*projectpostgres.Reader
}

func (p IssueMovePolicies) CheckLifecycleFields(ctx context.Context, query projects.Query, actor, projectID, _ string, _ projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error) {
	if _, err := p.LookupIn(ctx, query, actor, projectID); err != nil {
		return projects.LifecycleFieldsUnverified, err
	}
	return projects.LifecycleFieldsAllowed, nil
}

func (p IssueMovePolicies) IssueMoveThreshold(_ context.Context, _ projects.Query, _ string) (projects.Role, error) {
	return projects.Developer, nil
}

func (p IssueMovePolicies) IssueMoveDestination(ctx context.Context, tx projects.Query, actor string, scope issues.IssueMoveScope) (issues.IssueMoveDestination, error) {
	if _, err := p.LookupIn(ctx, tx, actor, scope.DestinationProjectID); err != nil {
		return issues.IssueMoveDestination{}, err
	}
	access, err := p.ReadAccess(ctx, tx, actor, scope.DestinationProjectID)
	if err != nil {
		return issues.IssueMoveDestination{}, err
	}
	if len(access) != 1 || access[0].Role == nil || *access[0].Role < projects.Reporter {
		return issues.IssueMoveDestination{}, projects.ErrUnavailable
	}
	workflow, err := p.IssueWritePolicy(ctx, tx, scope.DestinationProjectID)
	if err != nil {
		return issues.IssueMoveDestination{}, err
	}
	var mappedCategory string
	err = tx.QueryRow(ctx, `SELECT destination.id::text FROM project_categories destination
		JOIN project_categories source ON source.id=$1::uuid AND source.project_id=$2::uuid AND source.name=destination.name
		WHERE destination.project_id=$3::uuid AND destination.enabled`,
		scope.Current.CategoryID, scope.SourceProjectID, scope.DestinationProjectID).Scan(&mappedCategory)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.IssueMoveDestination{}, issues.ErrIssueMoveMapping
	}
	if err != nil {
		return issues.IssueMoveDestination{}, err
	}
	return issues.IssueMoveDestination{
		Category:       issues.IssueMoveCategory{SourceEligibility: issues.IssueMoveCategoryIneligible, SameName: []string{mappedCategory}},
		Workflow:       workflow,
		FieldsVerified: len(scope.Current.Fields) == 0,
	}, nil
}
