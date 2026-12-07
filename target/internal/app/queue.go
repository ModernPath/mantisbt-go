package app

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

type SnapshotProjects interface {
	LookupIn(context.Context, projects.Query, string, string) (projects.Project, error)
}

// QueueAccess connects Reporting to the same authorized Issues and Projects
// readers used by their standalone routes.
func QueueAccess(projectReader SnapshotProjects, issuesReader *issuepostgres.IssueReader) reportingpostgres.QueueAccess {
	access := reportingpostgres.QueueAccess{
		Project: func(ctx context.Context, tx pgx.Tx, actor, scope string) (projects.Project, error) {
			return projectReader.LookupIn(ctx, tx, actor, scope)
		},
		List: func(ctx context.Context, tx pgx.Tx, actor, scope string) (string, []any, error) {
			return issuesReader.AuthorizedIssues(ctx, tx, actor, scope, issues.ReadList)
		},
		Details: issuesReader.ReadDetails,
	}
	if policies, ok := projectReader.(projects.IssueWritePolicies); ok {
		access.IssueWritePolicy = policies.IssueWritePolicy
	}
	return access
}
