package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/projects"
)

// IssueWritePolicy reads the effective policy in the caller's owning-project snapshot.
// The Issues command acquires the shared authorization guard before calling it.
func (r *Reader) IssueWritePolicy(ctx context.Context, tx projects.Query, projectID string) (projects.IssueWritePolicy, error) {
	if !id.IsCanonical(projectID) {
		return projects.IssueWritePolicy{}, projects.ErrUnavailable
	}
	policy := projects.DefaultIssueWritePolicy()
	var assign *projects.Role
	var statuses, workflow, lifecycle []byte
	var priorities []int
	err := tx.QueryRow(ctx, `SELECT
		COALESCE(w.update_threshold,$2), w.assign_threshold, COALESCE(w.handle_threshold,$3),
		COALESCE(w.readonly_override,$4), COALESCE(w.readonly_status,$5), COALESCE(w.assigned_status,$6),
		COALESCE(w.auto_assign,$7), w.statuses, w.priorities, w.workflow, w.lifecycle
		FROM projects p LEFT JOIN project_issue_write_policies w ON w.project_id=p.id
		WHERE p.enabled AND p.id=$1::uuid`, projectID, policy.UpdateThreshold, policy.HandleThreshold,
		policy.ReadOnlyOverride, policy.ReadOnlyStatus, policy.AssignedStatus, policy.AutoAssign).Scan(
		&policy.UpdateThreshold, &assign, &policy.HandleThreshold, &policy.ReadOnlyOverride, &policy.ReadOnlyStatus,
		&policy.AssignedStatus, &policy.AutoAssign, &statuses, &priorities, &workflow, &lifecycle)
	if errors.Is(err, pgx.ErrNoRows) {
		return projects.IssueWritePolicy{}, projects.ErrUnavailable
	}
	if err != nil {
		return projects.IssueWritePolicy{}, err
	}
	policy.AssignThreshold = policy.HandleThreshold
	if assign != nil {
		policy.AssignThreshold = *assign
	}
	if priorities != nil {
		policy.Priorities = priorities
	}
	if !decodeIssuePolicy(statuses, &policy.Statuses) || !decodeIssuePolicy(workflow, &policy.Workflow) ||
		!decodeIssueLifecyclePolicy(lifecycle, &policy.Lifecycle) {
		return projects.IssueWritePolicy{}, projects.ErrInvalidIssueWritePolicy
	}
	if err := policy.Validate(); err != nil {
		return projects.IssueWritePolicy{}, err
	}
	return policy, nil
}

func decodeIssueLifecyclePolicy(data []byte, target *projects.IssueLifecyclePolicy) bool {
	if data == nil {
		return true
	}
	var overrides map[string]json.RawMessage
	if json.Unmarshal(data, &overrides) != nil {
		return false
	}
	for _, override := range overrides {
		if bytes.Equal(override, []byte("null")) {
			return false
		}
	}
	// An explicit resolution dictionary replaces the defaults together with its order.
	if _, present := overrides["resolution_keys"]; present {
		target.ResolutionKeys = nil
	}
	return decodeIssuePolicy(data, target)
}

func decodeIssuePolicy(data []byte, target any) bool {
	if data == nil {
		return true
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil
}
