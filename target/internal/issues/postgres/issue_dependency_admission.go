package postgres

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

type lifecycleChild struct {
	id, projectID, status string
	numericStatus         *int
	quarantined           bool
}

// A Resolve or Close transaction locks its own issue and all outgoing children
// in UUID order. Child status writers already lock their own issue row, and
// relationship writers take the same endpoint rows before the dependency guard.
func (r *IssueReader) lockLifecycleDependencyScope(ctx context.Context, tx pgx.Tx, actor, issueID, handler string) (issueWriteState, []lifecycleChild, error) {
	state, err := r.readLifecycleActorState(ctx, tx, actor, issueID)
	if err != nil {
		return issueWriteState{}, nil, err
	}
	children, err := readLifecycleChildren(ctx, tx, issueID)
	if err != nil {
		return issueWriteState{}, nil, err
	}
	const shared = `SELECT pg_advisory_xact_lock_shared(issue_attachment_authorization_key(current_schema(), $1, $2))`
	actors := []string{actor}
	if handler != "" && handler != actor {
		actors = append(actors, handler)
	}
	slices.Sort(actors)
	for _, guardedActor := range actors {
		if _, err := tx.Exec(ctx, shared, "actor", guardedActor); err != nil {
			return issueWriteState{}, nil, err
		}
	}
	ownerIDs := []string{state.projectID}
	issueIDs := []string{issueID}
	for _, child := range children {
		ownerIDs = append(ownerIDs, child.projectID)
		issueIDs = append(issueIDs, child.id)
	}
	slices.Sort(ownerIDs)
	for _, owner := range slices.Compact(ownerIDs) {
		if _, err := tx.Exec(ctx, shared, "project", owner); err != nil {
			return issueWriteState{}, nil, err
		}
	}

	slices.Sort(issueIDs)
	issueIDs = slices.Compact(issueIDs)
	rows, err := tx.Query(ctx, `SELECT id::text FROM issues WHERE id=ANY($1::uuid[]) ORDER BY id FOR UPDATE`, issueIDs)
	if err != nil {
		return issueWriteState{}, nil, err
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return issueWriteState{}, nil, err
	}
	if !slices.Equal(issueIDs, locked) {
		return issueWriteState{}, nil, errIssueWriteProjectChanged
	}
	if err := lockIssueDependencyParents(ctx, tx, []string{issueID}); err != nil {
		return issueWriteState{}, nil, err
	}
	after, err := r.readLifecycleActorState(ctx, tx, actor, issueID)
	if err != nil {
		return issueWriteState{}, nil, err
	}
	freshChildren, err := readLifecycleChildren(ctx, tx, issueID)
	if err != nil {
		return issueWriteState{}, nil, err
	}
	if state.projectID != after.projectID || !slices.EqualFunc(children, freshChildren, sameLifecycleChildScope) {
		// An edge or an owner changed before the guards. Restart without retaining
		// any locks rather than extending a partially ordered scope.
		return issueWriteState{}, nil, errIssueWriteProjectChanged
	}
	return after, freshChildren, nil
}

func sameLifecycleChildScope(a, b lifecycleChild) bool {
	return a.id == b.id && a.projectID == b.projectID && a.quarantined == b.quarantined
}

func (r *IssueReader) readLifecycleActorState(ctx context.Context, tx pgx.Tx, actor, issueID string) (issueWriteState, error) {
	var state issueWriteState
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return state, err
	}
	err = tx.QueryRow(ctx, cte+`SELECT id::text, project_id::text, read_role, write_revision,
		reporter_id, status, legacy_status, resolution, legacy_resolution, assignee_id
		FROM authorized_issues WHERE id=$4::uuid`, append(args, issueID)...).Scan(&state.issueID, &state.projectID,
		&state.role, &state.revision, &state.reporter, &state.status, &state.numericStatus, &state.resolution, &state.numericResolution, &state.assignee)
	if errors.Is(err, pgx.ErrNoRows) {
		err = issues.ErrIssueUnavailable
	}
	return state, err
}

// The caller authorizes the parent. Child identities and states stay internal to
// the guard, including children hidden from that actor.
func readLifecycleChildren(ctx context.Context, tx pgx.Tx, parentID string) ([]lifecycleChild, error) {
	rows, err := tx.Query(ctx, `WITH outgoing AS (
		SELECT target_issue_id AS child_id, id IS NULL AS quarantined FROM issue_relationship_projection
		WHERE source_issue_id=$1::uuid AND relationship_type=2
		UNION ALL
		SELECT source_issue_id, id IS NULL FROM issue_relationship_projection
		WHERE target_issue_id=$1::uuid AND relationship_type=3
	)
	SELECT child.id::text, child.project_id::text, child.status, child.legacy_status, outgoing.quarantined
	FROM outgoing JOIN issues child ON child.id=outgoing.child_id
	ORDER BY child.id, outgoing.quarantined`, parentID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (lifecycleChild, error) {
		var child lifecycleChild
		err := row.Scan(&child.id, &child.projectID, &child.status, &child.numericStatus, &child.quarantined)
		return child, err
	})
}

// An explicit AllowUnresolvedChildren override applies only to positively
// verified unresolved children. Ambiguous links and unknown policy stay closed.
func checkLifecycleDependencies(ctx context.Context, tx pgx.Tx, policies projects.IssueWritePolicies, parentID string, children []lifecycleChild) (issues.LifecycleDecision, error) {
	var unknown bool
	if err := tx.QueryRow(ctx, `SELECT issue_dependency_has_unknown_relationship($1::uuid)`, parentID).Scan(&unknown); err != nil {
		return issues.LifecycleUnverified, err
	}
	if unknown {
		return issues.LifecycleUnverified, nil
	}
	ownerPolicies := make(map[string]projects.IssueWritePolicy)
	decision := issues.LifecycleAllowed
	for _, child := range children {
		if child.quarantined {
			return issues.LifecycleUnverified, nil
		}
		policy, known := ownerPolicies[child.projectID]
		if !known {
			var err error
			policy, err = policies.IssueWritePolicy(ctx, tx, child.projectID)
			if errors.Is(err, projects.ErrInvalidIssueWritePolicy) || errors.Is(err, projects.ErrUnavailable) {
				return issues.LifecycleUnverified, nil
			}
			if err != nil {
				return issues.LifecycleUnverified, err
			}
			ownerPolicies[child.projectID] = policy
		}
		status, knownStatus := policy.CurrentStatus(child.status, child.numericStatus)
		currentRank, knownRank := policy.Rank(status.Code)
		resolvedRank, knownResolved := policy.Rank(policy.Lifecycle.ResolvedStatus)
		if !knownStatus || !knownRank || !knownResolved {
			return issues.LifecycleUnverified, nil
		}
		if currentRank < resolvedRank {
			decision = issues.LifecycleDenied
		}
	}
	return decision, nil
}
