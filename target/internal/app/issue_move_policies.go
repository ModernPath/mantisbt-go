package app

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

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

func (p IssueMovePolicies) CheckLifecycleFields(ctx context.Context, query projects.Query, actor, projectID, issueID string, action projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error) {
	if _, err := p.LookupIn(ctx, query, actor, projectID); err != nil {
		return projects.LifecycleFieldsUnverified, err
	}
	var policyVerified bool
	if err := query.QueryRow(ctx, `SELECT policy_verified FROM project_lifecycle_field_policies WHERE project_id=$1::uuid`, projectID).Scan(&policyVerified); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return projects.LifecycleFieldsUnverified, err
		}
	} else if !policyVerified {
		return projects.LifecycleFieldsUnverified, nil
	}
	var cond string
	switch action {
	case projects.LifecycleFieldsResolve:
		cond = "required_on_resolve"
	case projects.LifecycleFieldsClose:
		cond = "required_on_close"
	default:
		return projects.LifecycleFieldsUnverified, nil
	}
	rows, err := query.Query(ctx, `SELECT d.id::text, d.project_id::text, d.field_key, d.label, d.field_type,
			d.required_on_resolve, d.required_on_close, d.min_length, d.max_length, d.enum_options,
			d.read_threshold, d.write_threshold, d.policy_verified, v.value_text
		FROM project_lifecycle_field_definitions d
		LEFT JOIN issue_lifecycle_field_values v ON v.field_id = d.id AND v.issue_id = $2::uuid
		WHERE d.project_id = $1::uuid AND d.retired_at IS NULL AND d.`+cond, projectID, issueID)
	if err != nil {
		return projects.LifecycleFieldsUnverified, err
	}
	defer rows.Close()
	for rows.Next() {
		var def projects.LifecycleFieldDef
		var enumRaw []byte
		var val *string
		if err := rows.Scan(&def.ID, &def.ProjectID, &def.FieldKey, &def.Label, &def.FieldType,
			&def.RequiredOnResolve, &def.RequiredOnClose, &def.MinLength, &def.MaxLength, &enumRaw,
			&def.ReadThreshold, &def.WriteThreshold, &def.PolicyVerified, &val); err != nil {
			return projects.LifecycleFieldsUnverified, err
		}
		if err := json.Unmarshal(enumRaw, &def.EnumOptions); err != nil {
			return projects.LifecycleFieldsUnverified, nil
		}
		if !def.PolicyVerified {
			return projects.LifecycleFieldsUnverified, nil
		}
		if val == nil {
			return projects.LifecycleFieldsDenied, nil
		}
		if _, err := projects.ValidateLifecycleFieldValue(def, *val); err != nil {
			if errors.Is(err, projects.ErrLifecycleFieldUnverified) {
				return projects.LifecycleFieldsUnverified, nil
			}
			return projects.LifecycleFieldsDenied, nil
		}
	}
	if err := rows.Err(); err != nil {
		return projects.LifecycleFieldsUnverified, err
	}
	return projects.LifecycleFieldsAllowed, nil
}

func (p IssueMovePolicies) SaveIssueLifecycleFieldValues(ctx context.Context, tx pgx.Tx, actor, projectID, issueID string, values map[string]string) error {
	if len(values) > 64 {
		return projects.ErrLifecycleFieldInvalid
	}
	access, err := p.ReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		raw := values[key]
		var def projects.LifecycleFieldDef
		var enumRaw []byte
		err := tx.QueryRow(ctx, `SELECT id::text, project_id::text, field_key, label, field_type,
				required_on_resolve, required_on_close, min_length, max_length, enum_options,
				read_threshold, write_threshold, policy_verified
			FROM project_lifecycle_field_definitions
			WHERE project_id=$1::uuid AND field_key=$2 AND retired_at IS NULL FOR SHARE`, projectID, key).Scan(
			&def.ID, &def.ProjectID, &def.FieldKey, &def.Label, &def.FieldType,
			&def.RequiredOnResolve, &def.RequiredOnClose, &def.MinLength, &def.MaxLength, &enumRaw,
			&def.ReadThreshold, &def.WriteThreshold, &def.PolicyVerified)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(enumRaw, &def.EnumOptions); err != nil {
			return projects.ErrLifecycleFieldUnverified
		}
		if len(access) != 1 || access[0].Role == nil || *access[0].Role < def.WriteThreshold {
			return issues.ErrLifecycleFields
		}
		clean, err := projects.ValidateLifecycleFieldValue(def, raw)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_lifecycle_field_values (issue_id, field_id, value_text, updated_by)
			VALUES ($1::uuid, $2::uuid, $3, $4)
			ON CONFLICT (issue_id, field_id) DO UPDATE SET value_text=EXCLUDED.value_text, updated_by=EXCLUDED.updated_by, updated_at=current_timestamp`,
			issueID, def.ID, clean, actor); err != nil {
			return err
		}
	}
	return nil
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
