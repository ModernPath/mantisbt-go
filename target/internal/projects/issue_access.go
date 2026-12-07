package projects

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Role int16

const (
	Viewer    Role = 10
	Reporter  Role = 25
	Updater   Role = 40
	Developer Role = 55
	Manager   Role = 70
)

func (role Role) Valid() bool {
	switch role {
	case Viewer, Reporter, Updater, Developer, Manager:
		return true
	}
	return false
}

type LimitedViewMode string

const (
	LimitedViewNone     LimitedViewMode = "none"
	LimitedViewProject  LimitedViewMode = "project"
	LimitedViewReporter LimitedViewMode = "legacy_reporter"
	ReporterLimit                       = 26
)

type IssueReadPolicy struct {
	Read, Private, Limited int16
	Mode                   LimitedViewMode
}

func (policy IssueReadPolicy) Valid() bool {
	if (policy.Read != 0 && !Role(policy.Read).Valid()) || (policy.Private != 0 && !Role(policy.Private).Valid()) {
		return false
	}
	switch policy.Mode {
	case LimitedViewNone:
		return policy.Limited == 0
	case LimitedViewProject:
		return policy.Limited == 0 || Role(policy.Limited).Valid()
	case LimitedViewReporter:
		return policy.Limited == ReporterLimit
	}
	return false
}

// Query is the transaction-bound PostgreSQL query surface used by the read adapter.
type Query interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// IssueReadAccess is a currently visible project with an eligible read role.
// A nil Policy denotes the pilot fallback, with public and reporter-owned private issues.
type IssueReadAccess struct {
	Project Project
	Role    *Role
	Policy  *IssueReadPolicy
}

// IssueReadPolicies is the Projects-owned policy and metadata port for issue reads.
type IssueReadPolicies interface {
	ReadAccess(ctx context.Context, query Query, actor, projectID string) ([]IssueReadAccess, error)
	CategoryName(ctx context.Context, query Query, projectID, categoryID string) (string, error)
}
