package postgres

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

var _ issues.IssueDuplicateWriter = (*IssueReader)(nil)

type duplicateScope struct {
	source, original issueWriteState
	children         []lifecycleChild
	followers        []string
}

func (r *IssueReader) ResolveDuplicate(ctx context.Context, actor string, draft issues.IssueDuplicateDraft) (issues.IssueLifecycleWriteResult, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) || !issues.ValidID(draft.OriginalID) || draft.IssueID == draft.OriginalID {
		return issues.IssueLifecycleWriteResult{}, issues.ErrIssueUnavailable
	}
	if draft.Revision < 1 {
		return issues.IssueLifecycleWriteResult{}, issues.ErrInvalidLifecycleAction
	}
	for range 2 {
		result, err := r.resolveDuplicate(ctx, actor, draft)
		if !errors.Is(err, errIssueWriteProjectChanged) {
			return result, err
		}
	}
	return issues.IssueLifecycleWriteResult{}, issues.ErrIssueLifecycleStale
}

func (r *IssueReader) resolveDuplicate(ctx context.Context, actor string, draft issues.IssueDuplicateDraft) (issues.IssueLifecycleWriteResult, error) {
	var result issues.IssueLifecycleWriteResult
	policies, ok := r.projects.(projects.IssueWritePolicies)
	if !ok {
		return result, issues.ErrLifecycleUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return result, err
	}
	defer rollbackNoteTransaction(tx)
	pair := orderIssueRelationship(draft.IssueID, draft.OriginalID, issues.RelationshipDuplicateOf)
	scope, err := r.lockDuplicateScope(ctx, tx, actor, draft, pair)
	if err != nil {
		return result, err
	}
	originalPolicy, err := r.readIssueWritePolicy(ctx, tx, scope.original.projectID)
	if err != nil {
		return result, err
	}
	// Legacy duplicate admission asks whether the actor can update the
	// original. Its current status does not independently forbid selection.
	if scope.original.role == nil || !scope.original.role.Valid() || !originalPolicy.UpdateThreshold.Valid() ||
		*scope.original.role < originalPolicy.UpdateThreshold {
		return result, issues.ErrRelationshipForbidden
	}
	policy, err := r.readIssueWritePolicy(ctx, tx, scope.source.projectID)
	if err != nil {
		return result, err
	}
	beforeStatus, statusKnown := policy.CurrentStatus(scope.source.status, scope.source.numericStatus)
	beforeResolution, resolutionKnown := policy.Lifecycle.CurrentResolution(scope.source.resolution, scope.source.numericResolution)
	duplicateCode, duplicateKnown := duplicateResolutionCode(policy.Lifecycle)
	if !statusKnown || !resolutionKnown || !duplicateKnown {
		return result, issues.ErrLifecycleUnavailable
	}
	current := issues.LifecycleState{Status: beforeStatus.Code, Resolution: beforeResolution.Code, ActorIsReporter: scope.source.reporter == actor}
	if scope.source.role != nil {
		current.ActorRole = *scope.source.role
	}
	request := issues.LifecycleRequest{Action: issues.ResolveIssue, Status: &policy.Lifecycle.ResolvedStatus, Resolution: &duplicateCode}
	decision, err := r.admitDuplicateResolution(ctx, tx, actor, draft.Revision, policies, policy, scope, current, request)
	if err != nil {
		return result, err
	}
	afterStatus, known := policy.Status(decision.Status)
	if !known {
		return result, issues.ErrLifecycleUnavailable
	}
	followers, err := r.eligibleDuplicateFollowers(ctx, tx, scope)
	if err != nil {
		return result, err
	}
	edgeID, err := writeDuplicateRelationship(ctx, tx, actor, pair)
	if err != nil {
		return result, err
	}
	var changedAt time.Time
	err = tx.QueryRow(ctx, `UPDATE issues SET status=$2,legacy_status=$3,resolution='duplicate',legacy_resolution=$4,
		write_revision=write_revision+1,updated_at=clock_timestamp()
		WHERE id=$1::uuid RETURNING write_revision,updated_at`, draft.IssueID, afterStatus.Key, afterStatus.Code, duplicateCode).
		Scan(&result.Revision, &changedAt)
	if err != nil {
		return issues.IssueLifecycleWriteResult{}, err
	}
	fields := make(map[string]issueChangeValue, 2)
	addIssueChange(fields, "status", beforeStatus.Key, afterStatus.Key)
	addIssueChange(fields, "resolution", beforeResolution.Key, "duplicate")
	if err := appendIssueChange(ctx, tx, draft.IssueID, result.Revision, actor, changedAt, fields, nil, "issue_duplicate_resolved"); err != nil {
		return issues.IssueLifecycleWriteResult{}, err
	}
	if len(followers) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO issue_monitors(issue_id,actor_id)
			SELECT $1::uuid, follower FROM unnest($2::text[]) follower ORDER BY follower
			ON CONFLICT (issue_id,actor_id) DO NOTHING`, draft.OriginalID, followers); err != nil {
			return issues.IssueLifecycleWriteResult{}, err
		}
	}
	if _, err := tx.Exec(ctx, `SELECT append_issue_duplicate_event($1::uuid,$2::uuid,$3::uuid,$4)`,
		draft.IssueID, draft.OriginalID, edgeID, result.Revision); err != nil {
		return issues.IssueLifecycleWriteResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.IssueLifecycleWriteResult{}, err
	}
	result.ProjectID, result.Transition = scope.source.projectID, decision
	return result, nil
}

func duplicateResolutionCode(policy projects.IssueLifecyclePolicy) (int, bool) {
	var code int
	for candidate, name := range policy.ResolutionKeys {
		if name == "duplicate" {
			if code != 0 {
				return 0, false
			}
			code = candidate
		}
	}
	return code, code > 0
}

// This read-side offer only checks source action policy. The write still
// verifies linked fields, dependencies, and the selected original under locks.
func canResolveDuplicate(policy projects.IssueWritePolicy, actor string, state issueWriteState) bool {
	if state.role == nil || !state.role.Valid() {
		return false
	}
	status, statusKnown := policy.CurrentStatus(state.status, state.numericStatus)
	resolution, resolutionKnown := policy.Lifecycle.CurrentResolution(state.resolution, state.numericResolution)
	duplicateCode, duplicateKnown := duplicateResolutionCode(policy.Lifecycle)
	if !statusKnown || !resolutionKnown || !duplicateKnown {
		return false
	}
	current := issues.LifecycleState{Status: status.Code, Resolution: resolution.Code, ActorRole: *state.role, ActorIsReporter: state.reporter == actor}
	request := issues.LifecycleRequest{Action: issues.ResolveIssue, Status: &policy.Lifecycle.ResolvedStatus, Resolution: &duplicateCode}
	_, err := issues.DecideIssueTransition(lifecyclePolicy(policy), current, request, issues.LifecycleChecks{})
	return errors.Is(err, issues.ErrLifecycleFields)
}

func (r *IssueReader) admitDuplicateResolution(ctx context.Context, tx pgx.Tx, actor string, revision int64, policies projects.IssueWritePolicies,
	policy projects.IssueWritePolicy, scope duplicateScope, current issues.LifecycleState, request issues.LifecycleRequest,
) (issues.LifecycleResult, error) {
	workflow := lifecyclePolicy(policy)
	_, err := issues.DecideIssueTransition(workflow, current, request, issues.LifecycleChecks{})
	if !errors.Is(err, issues.ErrLifecycleFields) {
		return issues.LifecycleResult{}, err
	}
	dependencies, err := r.checkGuardedLifecycleFields(ctx, tx, actor, scope.source, scope.children, policies,
		projects.LifecycleFieldsResolve, revision)
	if err != nil {
		return issues.LifecycleResult{}, err
	}
	return issues.DecideIssueTransition(workflow, current, request, issues.LifecycleChecks{
		RequiredFields: issues.LifecycleAllowed, Dependencies: dependencies,
	})
}

func (r *IssueReader) readDuplicateScope(ctx context.Context, tx pgx.Tx, actor string, draft issues.IssueDuplicateDraft) (duplicateScope, error) {
	var scope duplicateScope
	var err error
	scope.source, err = r.readLifecycleActorState(ctx, tx, actor, draft.IssueID)
	if err != nil {
		return scope, err
	}
	scope.original, err = r.readLifecycleActorState(ctx, tx, actor, draft.OriginalID)
	if err != nil {
		return scope, err
	}
	scope.children, err = readLifecycleChildren(ctx, tx, draft.IssueID)
	if err != nil {
		return scope, err
	}
	rows, err := tx.Query(ctx, `SELECT actor FROM (
		SELECT reporter_id AS actor FROM issues WHERE id=$1::uuid
		UNION SELECT assignee_id FROM issues WHERE id=$1::uuid
		UNION SELECT actor_id FROM issue_monitors WHERE issue_id=$1::uuid
	) followers WHERE actor IS NOT NULL AND actor<>'' ORDER BY actor`, draft.IssueID)
	if err != nil {
		return scope, err
	}
	scope.followers, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return scope, err
}

func (r *IssueReader) lockDuplicateScope(ctx context.Context, tx pgx.Tx, actor string, draft issues.IssueDuplicateDraft, pair storedIssueRelationship) (duplicateScope, error) {
	before, err := r.readDuplicateScope(ctx, tx, actor, draft)
	if err != nil {
		return duplicateScope{}, err
	}
	const lock = `SELECT pg_advisory_xact_lock_shared(issue_attachment_authorization_key(current_schema(), $1, $2))`
	actors := append(slices.Clone(before.followers), actor)
	slices.Sort(actors)
	for _, id := range slices.Compact(actors) {
		if _, err := tx.Exec(ctx, lock, "actor", id); err != nil {
			return duplicateScope{}, err
		}
	}
	projectsToGuard := []string{before.source.projectID, before.original.projectID}
	issuesToGuard := []string{pair.source, pair.target}
	for _, child := range before.children {
		projectsToGuard = append(projectsToGuard, child.projectID)
		issuesToGuard = append(issuesToGuard, child.id)
	}
	slices.Sort(projectsToGuard)
	for _, id := range slices.Compact(projectsToGuard) {
		if _, err := tx.Exec(ctx, lock, "project", id); err != nil {
			return duplicateScope{}, err
		}
	}
	slices.Sort(issuesToGuard)
	issuesToGuard = slices.Compact(issuesToGuard)
	rows, err := tx.Query(ctx, `SELECT id::text FROM issues WHERE id=ANY($1::uuid[]) ORDER BY id FOR UPDATE`, issuesToGuard)
	if err != nil {
		return duplicateScope{}, err
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return duplicateScope{}, err
	}
	if !slices.Equal(issuesToGuard, locked) {
		return duplicateScope{}, errIssueWriteProjectChanged
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(issue_relationship_pair_lock_key($1::uuid,$2::uuid))`, pair.source, pair.target); err != nil {
		return duplicateScope{}, err
	}
	if err := lockIssueDependencyParents(ctx, tx, []string{pair.source, pair.target}); err != nil {
		return duplicateScope{}, err
	}
	after, err := r.readDuplicateScope(ctx, tx, actor, draft)
	if err != nil {
		return duplicateScope{}, err
	}
	if before.source.projectID != after.source.projectID || before.original.projectID != after.original.projectID ||
		!slices.Equal(before.followers, after.followers) || !slices.EqualFunc(before.children, after.children, sameLifecycleChildScope) {
		return duplicateScope{}, errIssueWriteProjectChanged
	}
	held, err := relationshipPairQuarantined(ctx, tx, pair)
	if err != nil {
		return duplicateScope{}, err
	}
	if held {
		return duplicateScope{}, issues.ErrRelationshipForbidden
	}
	return after, nil
}

func (r *IssueReader) eligibleDuplicateFollowers(ctx context.Context, tx pgx.Tx, scope duplicateScope) ([]string, error) {
	if r.profiles == nil {
		return nil, issues.ErrLifecycleUnavailable
	}
	var eligible []string
	for _, actor := range scope.followers {
		if username, enabled := r.profiles.Username(actor); !enabled || username == "" {
			continue
		}
		cte, args, err := r.AuthorizedIssues(ctx, tx, actor, scope.original.projectID, issues.ReadDetail)
		if err != nil {
			return nil, err
		}
		var visible bool
		if err := tx.QueryRow(ctx, cte+`SELECT EXISTS (SELECT 1 FROM authorized_issues WHERE id=$4::uuid)`,
			append(args, scope.original.issueID)...).Scan(&visible); err != nil {
			return nil, err
		}
		if visible {
			eligible = append(eligible, actor)
		}
	}
	return eligible, nil
}

func writeDuplicateRelationship(ctx context.Context, tx pgx.Tx, actor string, pair storedIssueRelationship) (string, error) {
	var id string
	var prior int
	err := tx.QueryRow(ctx, `SELECT id::text,relationship_type FROM issue_relationships
		WHERE source_issue_id=$1::uuid AND target_issue_id=$2::uuid`, pair.source, pair.target).Scan(&id, &prior)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.QueryRow(ctx, `INSERT INTO issue_relationships (source_issue_id,target_issue_id,relationship_type)
			VALUES ($1::uuid,$2::uuid,$3) RETURNING id::text`, pair.source, pair.target, pair.kind).Scan(&id); err != nil {
			return "", err
		}
		return id, writeRelationshipActivity(ctx, tx, actor, pair, "relationship_added", nil, &pair.kind)
	}
	if err != nil || prior == pair.kind {
		return id, err
	}
	if _, err := tx.Exec(ctx, `UPDATE issue_relationships SET relationship_type=$2,version=version+1 WHERE id=$1::uuid`, id, pair.kind); err != nil {
		return "", err
	}
	return id, writeRelationshipActivity(ctx, tx, actor, pair, "relationship_changed", &prior, &pair.kind)
}
