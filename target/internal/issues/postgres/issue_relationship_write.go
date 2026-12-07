package postgres

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

var _ issues.RelationshipWriter = (*IssueReader)(nil)

type storedIssueRelationship struct {
	id, source, target string
	kind               int
	version            int64
}

func orderIssueRelationship(source, target string, kind int) storedIssueRelationship {
	if target < source {
		source, target = target, source
		kind = issues.ComplementRelationship(kind)
	}
	return storedIssueRelationship{source: source, target: target, kind: kind}
}

func (edge storedIssueRelationship) sibling(issueID string) string {
	if edge.source == issueID {
		return edge.target
	}
	return edge.source
}

func (edge storedIssueRelationship) view(issueID, siblingSummary string) issues.Relationship {
	kind := edge.kind
	if edge.target == issueID {
		kind = issues.ComplementRelationship(kind)
	}
	return issues.Relationship{ID: edge.id, Version: edge.version, Kind: kind,
		SiblingID: edge.sibling(issueID), SiblingSummary: siblingSummary}
}

// Epic 944 L1–L3: one normalized pair, with initiation permissions checked
// independently of the visible sibling's write permissions.
func (r *IssueReader) PutIssueRelationship(ctx context.Context, actor, issueID, siblingID string, kind int) error {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(siblingID) || issueID == siblingID ||
		kind < issues.RelationshipRelated || kind > issues.RelationshipChildOf {
		return issues.ErrInvalidRelationship
	}
	pair := orderIssueRelationship(issueID, siblingID, kind)
	return r.writeIssueRelationship(ctx, func(tx pgx.Tx) error {
		if err := r.guardRelationshipPair(ctx, tx, actor, issueID, pair); err != nil {
			return err
		}
		var existing storedIssueRelationship
		err := tx.QueryRow(ctx, `SELECT id::text, relationship_type, version FROM issue_relationships
			WHERE source_issue_id=$1::uuid AND target_issue_id=$2::uuid`, pair.source, pair.target).
			Scan(&existing.id, &existing.kind, &existing.version)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := tx.Exec(ctx, `INSERT INTO issue_relationships (source_issue_id,target_issue_id,relationship_type)
				VALUES ($1::uuid,$2::uuid,$3)`, pair.source, pair.target, pair.kind); err != nil {
				return err
			}
			return writeRelationshipActivity(ctx, tx, actor, pair, "relationship_added", nil, &pair.kind)
		}
		if err != nil {
			return err
		}
		if existing.kind == issues.RelationshipDuplicateOf || existing.kind == issues.RelationshipHasDuplicate {
			return issues.ErrRelationshipForbidden
		}
		if pair.kind == existing.kind {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE issue_relationships SET relationship_type=$2,version=version+1
			WHERE id=$1::uuid`, existing.id, pair.kind); err != nil {
			return err
		}
		return writeRelationshipActivity(ctx, tx, actor, pair, "relationship_changed", &existing.kind, &pair.kind)
	})
}

func (r *IssueReader) ReadIssueRelationshipRemoval(ctx context.Context, actor, issueID, edgeID string) (issues.Relationship, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(edgeID) {
		return issues.Relationship{}, issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.Relationship{}, err
	}
	defer rollbackNoteTransaction(tx)
	edge, err := readRelationshipByID(ctx, tx, issueID, edgeID)
	if err != nil {
		return issues.Relationship{}, err
	}
	states, err := r.readRelationshipEndpoints(ctx, tx, actor, edge)
	if err != nil {
		return issues.Relationship{}, err
	}
	if err := r.authorizeRelationshipInitiator(ctx, tx, states[issueID]); err != nil {
		return issues.Relationship{}, err
	}
	quarantined, err := relationshipPairQuarantined(ctx, tx, edge)
	if err != nil {
		return issues.Relationship{}, err
	}
	if quarantined {
		return issues.Relationship{}, issues.ErrIssueUnavailable
	}
	return edge.view(issueID, states[edge.sibling(issueID)].summary), tx.Commit(ctx)
}

// Epic 944 R1–R3: the displayed edge version must still describe that pair when removed.
func (r *IssueReader) RemoveIssueRelationship(ctx context.Context, actor, issueID, edgeID string, version int64) error {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(edgeID) || version < 1 {
		return issues.ErrIssueUnavailable
	}
	return r.writeIssueRelationship(ctx, func(tx pgx.Tx) error {
		pair, err := readRelationshipByID(ctx, tx, issueID, edgeID)
		if err != nil {
			return err
		}
		if err := r.guardRelationshipPair(ctx, tx, actor, issueID, pair); err != nil {
			return err
		}
		current, err := readRelationshipByID(ctx, tx, issueID, edgeID)
		if err != nil {
			return err
		}
		if current.version != version || current.source != pair.source || current.target != pair.target {
			return issues.ErrRelationshipStale
		}
		if _, err := tx.Exec(ctx, `DELETE FROM issue_relationships WHERE id=$1::uuid`, edgeID); err != nil {
			return err
		}
		return writeRelationshipActivity(ctx, tx, actor, current, "relationship_removed", &current.kind, nil)
	})
}

func (r *IssueReader) writeIssueRelationship(ctx context.Context, write func(pgx.Tx) error) error {
	for range 2 {
		err := func() error {
			tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
			if err != nil {
				return err
			}
			defer rollbackNoteTransaction(tx)
			if err := write(tx); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
		if !errors.Is(err, errIssueWriteProjectChanged) {
			return err
		}
	}
	return issues.ErrRelationshipStale
}

func readRelationshipByID(ctx context.Context, query pgx.Tx, issueID, edgeID string) (storedIssueRelationship, error) {
	var edge storedIssueRelationship
	err := query.QueryRow(ctx, `SELECT id::text, source_issue_id::text, target_issue_id::text, relationship_type, version
		FROM issue_relationships WHERE id=$1::uuid AND $2::uuid IN (source_issue_id,target_issue_id)`, edgeID, issueID).
		Scan(&edge.id, &edge.source, &edge.target, &edge.kind, &edge.version)
	if errors.Is(err, pgx.ErrNoRows) {
		err = issues.ErrIssueUnavailable
	}
	return edge, err
}

func (r *IssueReader) readRelationshipEndpoints(ctx context.Context, tx pgx.Tx, actor string, pair storedIssueRelationship) (map[string]issueWriteState, error) {
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, cte+`SELECT id::text, project_id::text, read_role, status, legacy_status, summary
		FROM authorized_issues WHERE id IN ($4::uuid,$5::uuid)`, append(args, pair.source, pair.target)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := make(map[string]issueWriteState, 2)
	for rows.Next() {
		var state issueWriteState
		if err := rows.Scan(&state.issueID, &state.projectID, &state.role, &state.status, &state.numericStatus, &state.summary); err != nil {
			return nil, err
		}
		states[state.issueID] = state
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(states) != 2 {
		return nil, issues.ErrIssueUnavailable
	}
	return states, nil
}

func (r *IssueReader) authorizeRelationshipInitiator(ctx context.Context, tx pgx.Tx, state issueWriteState) error {
	policy, err := r.readIssueWritePolicy(ctx, tx, state.projectID)
	if err != nil {
		return err
	}
	if controls := r.issueEditPermissions(policy, state); controls == nil || !controls.CanEdit {
		return issues.ErrRelationshipForbidden
	}
	return nil
}

func (r *IssueReader) guardRelationshipPair(ctx context.Context, tx pgx.Tx, actor, issueID string, pair storedIssueRelationship) error {
	before, err := r.readRelationshipEndpoints(ctx, tx, actor, pair)
	if err != nil {
		return err
	}
	const shared = `SELECT pg_advisory_xact_lock_shared(issue_attachment_authorization_key(current_schema(), $1, $2))`
	if _, err := tx.Exec(ctx, shared, "actor", actor); err != nil {
		return err
	}
	owners := []string{before[pair.source].projectID, before[pair.target].projectID}
	slices.Sort(owners)
	for _, owner := range slices.Compact(owners) {
		if _, err := tx.Exec(ctx, shared, "project", owner); err != nil {
			return err
		}
	}
	rows, err := tx.Query(ctx, `SELECT id::text FROM issues WHERE id IN ($1::uuid,$2::uuid) ORDER BY id FOR UPDATE`, pair.source, pair.target)
	if err != nil {
		return err
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(locked) != 2 {
		return issues.ErrIssueUnavailable
	}
	after, err := r.readRelationshipEndpoints(ctx, tx, actor, pair)
	if err != nil {
		return err
	}
	for _, id := range locked {
		if before[id].projectID != after[id].projectID {
			return errIssueWriteProjectChanged
		}
	}
	if err := r.authorizeRelationshipInitiator(ctx, tx, after[issueID]); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(issue_relationship_pair_lock_key($1::uuid,$2::uuid))`, pair.source, pair.target); err != nil {
		return err
	}
	// Either endpoint can become the old or new semantic parent on a replacement.
	if err := lockIssueDependencyParents(ctx, tx, locked); err != nil {
		return err
	}
	quarantined, err := relationshipPairQuarantined(ctx, tx, pair)
	if err != nil {
		return err
	}
	if quarantined {
		return issues.ErrRelationshipForbidden
	}
	return nil
}

func relationshipPairQuarantined(ctx context.Context, tx pgx.Tx, pair storedIssueRelationship) (bool, error) {
	var quarantined bool
	err := tx.QueryRow(ctx, `SELECT issue_relationship_pair_quarantined($1::uuid,$2::uuid)`, pair.source, pair.target).Scan(&quarantined)
	return quarantined, err
}

// lockIssueDependencyParents takes a sorted, unique list. Both writers and the
// future guarded Resolve/Close predicate use the same parent advisory guard.
func lockIssueDependencyParents(ctx context.Context, tx pgx.Tx, sortedParents []string) error {
	const lock = `SELECT pg_advisory_xact_lock(issue_attachment_authorization_key(current_schema(), 'dependency', $1))`
	for _, parent := range sortedParents {
		if _, err := tx.Exec(ctx, lock, parent); err != nil {
			return err
		}
	}
	return nil
}

func writeRelationshipActivity(ctx context.Context, tx pgx.Tx, actor string, pair storedIssueRelationship, event string, prior, next *int) error {
	var at time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		return err
	}
	const entry = `INSERT INTO issue_relationship_activity (issue_id,sibling_id,actor_id,event_type,prior_kind,next_kind,created_at)
		VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,$7)`
	if _, err := tx.Exec(ctx, entry, pair.source, pair.target, actor, event, prior, next, at); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, entry, pair.target, pair.source, actor, event, complementOptional(prior), complementOptional(next), at); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE issues SET updated_at=GREATEST(updated_at,$3) WHERE id IN ($1::uuid,$2::uuid)`, pair.source, pair.target, at)
	return err
}

func complementOptional(kind *int) *int {
	if kind == nil {
		return nil
	}
	complement := issues.ComplementRelationship(*kind)
	return &complement
}
