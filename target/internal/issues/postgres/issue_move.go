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

var _ issues.IssueMover = (*IssueReader)(nil)

func (r *IssueReader) MoveIssue(ctx context.Context, actor string, draft issues.IssueMoveDraft) (issues.IssueMoveResult, error) {
	if actor == "" {
		return issues.IssueMoveResult{}, issues.ErrIssueUnavailable
	}
	draft, err := draft.Normalize()
	if err != nil {
		return issues.IssueMoveResult{}, err
	}
	movePolicies, moveReady := r.projects.(issues.IssueMovePolicies)
	writePolicies, writeReady := r.projects.(projects.IssueWritePolicies)
	if !moveReady || !writeReady {
		return issues.IssueMoveResult{}, issues.ErrIssueMoveUnavailable
	}
	for range 2 {
		result, err := r.moveIssue(ctx, actor, draft, movePolicies, writePolicies)
		if !errors.Is(err, errIssueWriteProjectChanged) {
			return result, err
		}
	}
	return issues.IssueMoveResult{}, issues.ErrIssueMoveStale
}

func (r *IssueReader) moveIssue(ctx context.Context, actor string, draft issues.IssueMoveDraft,
	movePolicies issues.IssueMovePolicies, writePolicies projects.IssueWritePolicies,
) (issues.IssueMoveResult, error) {
	var result issues.IssueMoveResult
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return result, err
	}
	defer rollbackNoteTransaction(tx)
	source, err := r.lockIssueMoveScope(ctx, tx, actor, draft.IssueID, draft.DestinationID)
	if err != nil {
		return result, err
	}
	if source.projectID == draft.DestinationID {
		return result, issues.ErrInvalidIssueMove
	}
	threshold, err := movePolicies.IssueMoveThreshold(ctx, tx, source.projectID)
	if err != nil {
		return result, err
	}
	policy, err := writePolicies.IssueWritePolicy(ctx, tx, source.projectID)
	if err != nil {
		if errors.Is(err, projects.ErrInvalidIssueWritePolicy) {
			err = issues.ErrIssueMoveUnavailable
		}
		return result, err
	}
	status, knownStatus := policy.CurrentStatus(source.status, source.numericStatus)
	resolution, knownResolution := policy.Lifecycle.CurrentResolution(source.resolution, source.numericResolution)
	if !threshold.Valid() || !knownStatus || !knownResolution {
		return result, issues.ErrIssueMoveUnavailable
	}
	if source.role == nil || !source.role.Valid() || *source.role < threshold ||
		(!policy.Precedes(status.Code, policy.ReadOnlyStatus) && *source.role < policy.ReadOnlyOverride) {
		return result, issues.ErrIssueMoveForbidden
	}
	if source.revision != draft.Revision {
		return result, issues.ErrIssueMoveStale
	}
	var unknown bool
	if err := tx.QueryRow(ctx, `SELECT issue_dependency_has_unknown_relationship($1::uuid)`, draft.IssueID).Scan(&unknown); err != nil {
		return result, err
	}
	if unknown {
		return result, issues.ErrIssueMoveUnavailable
	}
	var current issues.IssueMoveState
	current.Status, current.Resolution = status, resolution
	if err := readIssueMoveValues(ctx, tx, draft.IssueID, &current); err != nil {
		return result, err
	}
	destination, err := movePolicies.IssueMoveDestination(ctx, tx, actor, issues.IssueMoveScope{
		IssueID: draft.IssueID, SourceProjectID: source.projectID, DestinationProjectID: draft.DestinationID, Current: current,
	})
	if err != nil {
		if errors.Is(err, projects.ErrUnavailable) {
			err = issues.ErrIssueMoveForbidden
		}
		return result, err
	}
	change, err := issues.PlanIssueMove(current, destination)
	if err != nil {
		return result, err
	}
	// The current Inspector and Reporting require a category row in the
	// destination project. A provider cannot make a cross-project read work
	// by asserting policy without the corresponding projection support.
	name, err := r.projects.CategoryName(ctx, tx, draft.DestinationID, change.CategoryID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && name == "") {
		return result, issues.ErrIssueMoveMapping
	}
	if err != nil {
		return result, err
	}
	var changedAt time.Time
	err = tx.QueryRow(ctx, `UPDATE issues SET project_id=$2::uuid,category_id=$3::uuid,status=$4,legacy_status=$5,
		resolution=$6,legacy_resolution=$7,version=$8,fixed_in_version=$9,target_version=$10,
		write_revision=write_revision+1,updated_at=clock_timestamp()
		WHERE id=$1::uuid RETURNING write_revision,updated_at`, draft.IssueID, draft.DestinationID, change.CategoryID,
		change.Status.Key, change.Status.Code, change.Resolution.Key, change.Resolution.Code,
		change.Versions.Version, change.Versions.FixedIn, change.Versions.Target).Scan(&result.Revision, &changedAt)
	if err != nil {
		return issues.IssueMoveResult{}, err
	}
	if err := writeMovedFields(ctx, tx, draft.IssueID, current.Fields, change.Fields); err != nil {
		return issues.IssueMoveResult{}, err
	}
	readable, noteID, err := r.readIssueMoveDestination(ctx, tx, actor, draft, change.Status.Key, changedAt)
	if err != nil {
		return issues.IssueMoveResult{}, err
	}
	fields := issueMoveChanges(source, draft.DestinationID, current, change)
	if err := appendIssueChange(ctx, tx, draft.IssueID, result.Revision, actor, changedAt, fields, nil, "issue_moved"); err != nil {
		return issues.IssueMoveResult{}, err
	}
	if _, err := tx.Exec(ctx, `SELECT append_issue_move_event($1::uuid,$2,$3::uuid,$4::uuid)`,
		draft.IssueID, result.Revision, source.projectID, noteID); err != nil {
		return issues.IssueMoveResult{}, err
	}
	if err := tx.Commit(ctx); err != nil || !readable {
		return issues.IssueMoveResult{}, err
	}
	result.IssueID, result.ProjectID = draft.IssueID, draft.DestinationID
	return result, nil
}

type issueMoveParent struct {
	id, projectID string
}

// The issue row also serializes note and attachment writers. Incoming semantic
// parents are discovered and reread in the same guard order as Resolve and
// relationship writes, so their dependency check cannot retain the old owner.
func (r *IssueReader) lockIssueMoveScope(ctx context.Context, tx pgx.Tx, actor, issueID, destinationID string) (issueWriteState, error) {
	source, err := r.readLifecycleActorState(ctx, tx, actor, issueID)
	if err != nil {
		return issueWriteState{}, err
	}
	parents, err := readIssueMoveParents(ctx, tx, issueID)
	if err != nil {
		return issueWriteState{}, err
	}
	const lock = `SELECT pg_advisory_xact_lock_shared(issue_attachment_authorization_key(current_schema(), $1, $2))`
	if _, err := tx.Exec(ctx, lock, "actor", actor); err != nil {
		return issueWriteState{}, err
	}
	projectIDs, issueIDs := []string{source.projectID, destinationID}, []string{issueID}
	parentIDs := make([]string, 0, len(parents))
	for _, parent := range parents {
		projectIDs = append(projectIDs, parent.projectID)
		issueIDs = append(issueIDs, parent.id)
		parentIDs = append(parentIDs, parent.id)
	}
	slices.Sort(projectIDs)
	for _, projectID := range slices.Compact(projectIDs) {
		if _, err := tx.Exec(ctx, lock, "project", projectID); err != nil {
			return issueWriteState{}, err
		}
	}
	slices.Sort(issueIDs)
	issueIDs = slices.Compact(issueIDs)
	rows, err := tx.Query(ctx, `SELECT id::text FROM issues WHERE id=ANY($1::uuid[]) ORDER BY id FOR UPDATE`, issueIDs)
	if err != nil {
		return issueWriteState{}, err
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return issueWriteState{}, err
	}
	if !slices.Equal(locked, issueIDs) {
		return issueWriteState{}, errIssueWriteProjectChanged
	}
	if err := lockIssueDependencyParents(ctx, tx, parentIDs); err != nil {
		return issueWriteState{}, err
	}
	after, err := r.readLifecycleActorState(ctx, tx, actor, issueID)
	if err != nil {
		return issueWriteState{}, err
	}
	freshParents, err := readIssueMoveParents(ctx, tx, issueID)
	if err != nil {
		return issueWriteState{}, err
	}
	if source.projectID != after.projectID || !slices.Equal(parents, freshParents) {
		return issueWriteState{}, errIssueWriteProjectChanged
	}
	return after, nil
}

func readIssueMoveParents(ctx context.Context, tx pgx.Tx, childID string) ([]issueMoveParent, error) {
	rows, err := tx.Query(ctx, `WITH incoming AS (
		SELECT source_issue_id AS parent_id FROM issue_relationship_projection WHERE target_issue_id=$1::uuid AND relationship_type=2
		UNION
		SELECT target_issue_id FROM issue_relationship_projection WHERE source_issue_id=$1::uuid AND relationship_type=3
	)
	SELECT parent.id::text,parent.project_id::text FROM incoming JOIN issues parent ON parent.id=incoming.parent_id
	ORDER BY parent.id`, childID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueMoveParent, error) {
		var parent issueMoveParent
		err := row.Scan(&parent.id, &parent.projectID)
		return parent, err
	})
}

func readIssueMoveValues(ctx context.Context, tx pgx.Tx, issueID string, current *issues.IssueMoveState) error {
	if err := tx.QueryRow(ctx, `SELECT category_id::text,version,fixed_in_version,target_version FROM issues WHERE id=$1::uuid`,
		issueID).Scan(&current.CategoryID, &current.Versions.Version, &current.Versions.FixedIn, &current.Versions.Target); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT legacy_field_id,value,choices,epoch_date FROM issue_custom_filter_values
		WHERE issue_id=$1::uuid ORDER BY legacy_field_id`, issueID)
	if err != nil {
		return err
	}
	current.Fields, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (issues.IssueMoveField, error) {
		var field issues.IssueMoveField
		err := row.Scan(&field.ID, &field.Text, &field.Choices, &field.Date)
		return field, err
	})
	return err
}

func writeMovedFields(ctx context.Context, tx pgx.Tx, issueID string, current, mapped []issues.IssueMoveField) error {
	if len(current) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM issue_custom_filter_values WHERE issue_id=$1::uuid`, issueID); err != nil {
		return err
	}
	if len(mapped) == 0 {
		return nil
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"issue_custom_filter_values"},
		[]string{"issue_id", "legacy_field_id", "value", "choices", "epoch_date"},
		pgx.CopyFromSlice(len(mapped), func(i int) ([]any, error) {
			field := mapped[i]
			return []any{issueID, field.ID, field.Text, field.Choices, field.Date}, nil
		}))
	return err
}

func issueMoveChanges(source issueWriteState, destinationID string, before, after issues.IssueMoveState) map[string]issueChangeValue {
	fields := make(map[string]issueChangeValue)
	addIssueChange(fields, "project", source.projectID, destinationID)
	addIssueChange(fields, "category", before.CategoryID, after.CategoryID)
	addIssueChange(fields, "status", source.status, after.Status.Key)
	addIssueChange(fields, "resolution", source.resolution, after.Resolution.Key)
	if source.numericStatus == nil || *source.numericStatus != after.Status.Code {
		fields["legacy_status"] = issueChangeValue{source.numericStatus, after.Status.Code}
	}
	if source.numericResolution == nil || *source.numericResolution != after.Resolution.Code {
		fields["legacy_resolution"] = issueChangeValue{source.numericResolution, after.Resolution.Code}
	}
	addIssueChange(fields, "version", before.Versions.Version, after.Versions.Version)
	addIssueChange(fields, "fixed_in_version", before.Versions.FixedIn, after.Versions.FixedIn)
	addIssueChange(fields, "target_version", before.Versions.Target, after.Versions.Target)
	slices.SortFunc(after.Fields, func(a, b issues.IssueMoveField) int { return a.ID - b.ID })
	if !slices.EqualFunc(before.Fields, after.Fields, func(a, b issues.IssueMoveField) bool {
		return a.ID == b.ID && sameMoveFieldValue(a.Text, b.Text) && sameMoveFieldValue(a.Date, b.Date) &&
			(a.Choices == nil) == (b.Choices == nil) && slices.Equal(a.Choices, b.Choices)
	}) {
		fields["custom_fields"] = issueChangeValue{before.Fields, after.Fields}
	}
	return fields
}

func sameMoveFieldValue[T comparable](a, b *T) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func (r *IssueReader) readIssueMoveDestination(ctx context.Context, tx pgx.Tx, actor string, draft issues.IssueMoveDraft,
	status string, changedAt time.Time,
) (bool, *string, error) {
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, draft.DestinationID, issues.ReadDetail)
	if err != nil {
		return false, nil, err
	}
	args = append(args, draft.IssueID)
	var scope noteIssueScope
	scope.status = status
	err = tx.QueryRow(ctx, cte+`SELECT i.read_role, `+selectNoteWritePolicy+`
		FROM authorized_issues i LEFT JOIN issue_note_policies policy ON policy.project_id=i.project_id
		WHERE i.id=$4::uuid`, args...).Scan(&scope.role, &scope.addThreshold, &scope.privateThreshold, &scope.readonlyOverride)
	if errors.Is(err, pgx.ErrNoRows) {
		if draft.Note != nil {
			return false, nil, issues.ErrNoteForbidden
		}
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	if draft.Note == nil {
		return true, nil, nil
	}
	if err := scope.authorize("public"); err != nil {
		return false, nil, err
	}
	var noteID string
	if err := tx.QueryRow(ctx, `INSERT INTO issue_notes (issue_id,author_id,note,visibility,created_at)
		VALUES ($1::uuid,$2,$3,'public',$4) RETURNING id::text`,
		draft.IssueID, actor, *draft.Note, changedAt).Scan(&noteID); err != nil {
		return false, nil, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO issue_note_activity (note_id,issue_id,actor_id,event_type,created_at)
		VALUES ($1::uuid,$2::uuid,$3,'note_added',$4)`, noteID, draft.IssueID, actor, changedAt)
	return true, &noteID, err
}
