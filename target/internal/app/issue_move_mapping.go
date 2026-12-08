package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

// MoveFieldDisposition describes how a source or destination lifecycle field
// is handled when moving an issue between projects.
type MoveFieldDisposition string

const (
	MoveFieldCarry         MoveFieldDisposition = "carry"
	MoveFieldDrop          MoveFieldDisposition = "drop"
	MoveFieldRequiresInput MoveFieldDisposition = "requires_input"
)

// MoveFieldMappingEntry describes the mapping outcome for a single field key.
type MoveFieldMappingEntry struct {
	FieldKey      string               `json:"field_key"`
	SourceFieldID string               `json:"source_field_id,omitempty"`
	DestFieldID   string               `json:"dest_field_id,omitempty"`
	SourceType    string               `json:"source_type,omitempty"`
	DestType      string               `json:"dest_type,omitempty"`
	Value         string               `json:"value,omitempty"`
	Disposition   MoveFieldDisposition `json:"disposition"`
	Required      bool                 `json:"required"`
	Reason        string               `json:"reason,omitempty"`
}

// MoveMappingPlan summarizes the lifecycle field mapping for moving an issue
// to a destination project.
type MoveMappingPlan struct {
	IssueID         string                  `json:"issue_id"`
	SourceProjectID string                  `json:"source_project_id"`
	DestProjectID   string                  `json:"dest_project_id"`
	Entries         []MoveFieldMappingEntry `json:"entries"`
	CanApply        bool                    `json:"can_apply"`
}

type sourceFieldValue struct {
	fieldID   string
	fieldKey  string
	fieldType string
	valueText string
}

// PlanIssueMoveMapping inspects actor access on destProjectID, loads the
// issue's current lifecycle field values and the destination project's active
// field definitions, and classifies each field as carry, drop, or requires_input.
func (p IssueMovePolicies) PlanIssueMoveMapping(ctx context.Context, query projects.Query, actor, issueID, destProjectID string) (MoveMappingPlan, error) {
	if _, err := p.LookupIn(ctx, query, actor, destProjectID); err != nil {
		return MoveMappingPlan{}, err
	}
	access, err := p.ReadAccess(ctx, query, actor, destProjectID)
	if err != nil {
		return MoveMappingPlan{}, err
	}
	if len(access) != 1 || access[0].Role == nil || *access[0].Role < projects.Reporter {
		return MoveMappingPlan{}, projects.ErrUnavailable
	}

	var sourceProjectID string
	err = query.QueryRow(ctx, `SELECT project_id::text FROM issues WHERE id = $1::uuid`, issueID).Scan(&sourceProjectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return MoveMappingPlan{}, projects.ErrUnavailable
	}
	if err != nil {
		return MoveMappingPlan{}, err
	}

	srcRows, err := query.Query(ctx, `SELECT v.field_id::text, d.field_key, d.field_type, v.value_text
		FROM issue_lifecycle_field_values v
		JOIN project_lifecycle_field_definitions d ON d.id = v.field_id
		WHERE v.issue_id = $1::uuid
		ORDER BY d.field_key`, issueID)
	if err != nil {
		return MoveMappingPlan{}, err
	}
	defer srcRows.Close()

	var srcValues []sourceFieldValue
	for srcRows.Next() {
		var sv sourceFieldValue
		if err := srcRows.Scan(&sv.fieldID, &sv.fieldKey, &sv.fieldType, &sv.valueText); err != nil {
			return MoveMappingPlan{}, err
		}
		srcValues = append(srcValues, sv)
	}
	if err := srcRows.Err(); err != nil {
		return MoveMappingPlan{}, err
	}

	destRows, err := query.Query(ctx, `SELECT id::text, project_id::text, field_key, label, field_type,
			required_on_resolve, required_on_close, min_length, max_length, enum_options,
			read_threshold, write_threshold, policy_verified
		FROM project_lifecycle_field_definitions
		WHERE project_id = $1::uuid AND retired_at IS NULL
		ORDER BY field_key`, destProjectID)
	if err != nil {
		return MoveMappingPlan{}, err
	}
	defer destRows.Close()

	destDefs := make(map[string]projects.LifecycleFieldDef)
	for destRows.Next() {
		var def projects.LifecycleFieldDef
		var enumRaw []byte
		if err := destRows.Scan(&def.ID, &def.ProjectID, &def.FieldKey, &def.Label, &def.FieldType,
			&def.RequiredOnResolve, &def.RequiredOnClose, &def.MinLength, &def.MaxLength, &enumRaw,
			&def.ReadThreshold, &def.WriteThreshold, &def.PolicyVerified); err != nil {
			return MoveMappingPlan{}, err
		}
		if err := json.Unmarshal(enumRaw, &def.EnumOptions); err != nil {
			return MoveMappingPlan{}, projects.ErrLifecycleFieldUnverified
		}
		destDefs[def.FieldKey] = def
	}
	if err := destRows.Err(); err != nil {
		return MoveMappingPlan{}, err
	}

	plan := MoveMappingPlan{
		IssueID:         issueID,
		SourceProjectID: sourceProjectID,
		DestProjectID:   destProjectID,
		CanApply:        true,
	}
	fulfilled := make(map[string]bool)

	for _, sv := range srcValues {
		destDef, ok := destDefs[sv.fieldKey]
		if !ok {
			plan.Entries = append(plan.Entries, MoveFieldMappingEntry{
				FieldKey:      sv.fieldKey,
				SourceFieldID: sv.fieldID,
				SourceType:    sv.fieldType,
				Value:         sv.valueText,
				Disposition:   MoveFieldDrop,
				Reason:        "missing_in_destination",
			})
			continue
		}
		required := destDef.RequiredOnResolve || destDef.RequiredOnClose
		if destDef.FieldType != sv.fieldType {
			plan.Entries = append(plan.Entries, MoveFieldMappingEntry{
				FieldKey:      sv.fieldKey,
				SourceFieldID: sv.fieldID,
				DestFieldID:   destDef.ID,
				SourceType:    sv.fieldType,
				DestType:      destDef.FieldType,
				Value:         sv.valueText,
				Disposition:   MoveFieldDrop,
				Required:      required,
				Reason:        "incompatible_type",
			})
			continue
		}
		clean, err := projects.ValidateLifecycleFieldValue(destDef, sv.valueText)
		if err != nil {
			plan.Entries = append(plan.Entries, MoveFieldMappingEntry{
				FieldKey:      sv.fieldKey,
				SourceFieldID: sv.fieldID,
				DestFieldID:   destDef.ID,
				SourceType:    sv.fieldType,
				DestType:      destDef.FieldType,
				Value:         sv.valueText,
				Disposition:   MoveFieldDrop,
				Required:      required,
				Reason:        "validation_failed",
			})
			continue
		}
		fulfilled[destDef.FieldKey] = true
		plan.Entries = append(plan.Entries, MoveFieldMappingEntry{
			FieldKey:      sv.fieldKey,
			SourceFieldID: sv.fieldID,
			DestFieldID:   destDef.ID,
			SourceType:    sv.fieldType,
			DestType:      destDef.FieldType,
			Value:         clean,
			Disposition:   MoveFieldCarry,
			Required:      required,
		})
	}

	for _, key := range slices.Sorted(maps.Keys(destDefs)) {
		destDef := destDefs[key]
		if !(destDef.RequiredOnResolve || destDef.RequiredOnClose) || fulfilled[key] {
			continue
		}
		plan.CanApply = false
		plan.Entries = append(plan.Entries, MoveFieldMappingEntry{
			FieldKey:    destDef.FieldKey,
			DestFieldID: destDef.ID,
			DestType:    destDef.FieldType,
			Disposition: MoveFieldRequiresInput,
			Required:    true,
			Reason:      "required_unfulfilled",
		})
	}

	return plan, nil
}

// ApplyIssueMoveMapping atomically applies a move mapping plan within tx:
// verifies all required destination fields are fulfilled (either carried or
// supplied via overrides), removes old field values, carries compatible values
// to destination field IDs, validates and saves overrides, updates
// issues.project_id, and records an 'issue_moved' entry in issue_history.
func (p IssueMovePolicies) ApplyIssueMoveMapping(ctx context.Context, tx pgx.Tx, actor, issueID, sourceProjectID, destProjectID string, overrides map[string]string) error {
	plan, err := p.PlanIssueMoveMapping(ctx, tx, actor, issueID, destProjectID)
	if err != nil {
		return err
	}
	if sourceProjectID != "" && plan.SourceProjectID != sourceProjectID {
		return issues.ErrIssueMoveMapping
	}

	for _, entry := range plan.Entries {
		if entry.Disposition != MoveFieldRequiresInput {
			continue
		}
		if _, ok := overrides[entry.FieldKey]; !ok {
			return fmt.Errorf("%w: missing required destination field %q", issues.ErrLifecycleFields, entry.FieldKey)
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM issue_lifecycle_field_values WHERE issue_id = $1::uuid`, issueID); err != nil {
		return err
	}

	for _, entry := range plan.Entries {
		if entry.Disposition != MoveFieldCarry {
			continue
		}
		if _, overridden := overrides[entry.FieldKey]; overridden {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_lifecycle_field_values (issue_id, field_id, value_text, updated_by)
			VALUES ($1::uuid, $2::uuid, $3, $4)
			ON CONFLICT (issue_id, field_id) DO UPDATE SET value_text=EXCLUDED.value_text, updated_by=EXCLUDED.updated_by, updated_at=current_timestamp`,
			issueID, entry.DestFieldID, entry.Value, actor); err != nil {
			return err
		}
	}

	if len(overrides) > 0 {
		if err := p.SaveIssueLifecycleFieldValues(ctx, tx, actor, destProjectID, issueID, overrides); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(ctx, `UPDATE issues SET project_id = $2::uuid WHERE id = $1::uuid`, issueID, destProjectID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1::uuid, $2, 'issue_moved')`, issueID, actor); err != nil {
		return err
	}

	return nil
}
