package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

// SaveRelationship creates or replaces the logical pair, preserving its opaque ID.
func (r *IssueReader) SaveRelationship(ctx context.Context, actor string, draft issues.RelationshipDraft) (issues.RelationshipView, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) || !issues.ValidID(draft.PeerIssueID) {
		return issues.RelationshipView{}, issues.ErrRelationshipUnavailable
	}
	pair, err := issues.NewRelationshipPair(draft.IssueID, draft.PeerIssueID, draft.Kind)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.RelationshipView{}, err
	}
	defer rollbackNoteWrite(tx)
	view, err := r.saveRelationshipInTx(ctx, tx, actor, draft.IssueID, draft.PeerIssueID, pair, nil)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.RelationshipView{}, err
	}
	return view, nil
}

// LinkReviewedDuplicate applies the ordinary Issues command in the caller's decision transaction.
// A reviewed duplicate can create the link or reuse an identical one. It cannot replace another link.
func (r *IssueReader) LinkReviewedDuplicate(ctx context.Context, tx pgx.Tx, actor, sourceID, originalID string, validate func(context.Context, pgx.Tx) error) (issues.RelationshipView, error) {
	if actor == "" || !issues.ValidID(sourceID) || !issues.ValidID(originalID) {
		return issues.RelationshipView{}, issues.ErrRelationshipUnavailable
	}
	if validate == nil {
		return issues.RelationshipView{}, issues.ErrInvalidRelationship
	}
	pair, err := issues.NewRelationshipPair(sourceID, originalID, issues.RelationshipDuplicateOf)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	return r.saveRelationshipInTx(ctx, tx, actor, sourceID, originalID, pair, validate)
}

func (r *IssueReader) saveRelationshipInTx(ctx context.Context, tx pgx.Tx, actor, sourceID, peerID string, pair issues.RelationshipPair, validate func(context.Context, pgx.Tx) error) (issues.RelationshipView, error) {
	cte, args, err := r.lockRelationshipPair(ctx, tx, actor, pair)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	source, err := readRelationshipEndpoint(ctx, tx, cte, args, sourceID)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	peer, err := readRelationshipEndpoint(ctx, tx, cte, args, peerID)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	if !source.mayWrite() {
		return issues.RelationshipView{}, issues.ErrRelationshipForbidden
	}
	record, err := saveRelationshipPair(ctx, tx, actor, pair, validate)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	return projectRelationshipView(record, source, peer)
}

// RemoveRelationship requires the currently authorized pair and confirmed version.
func (r *IssueReader) RemoveRelationship(ctx context.Context, actor string, draft issues.RelationshipRemovalDraft) (issues.RelationshipView, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) || !issues.ValidID(draft.RelationshipID) {
		return issues.RelationshipView{}, issues.ErrRelationshipUnavailable
	}
	if draft.Version < 1 {
		return issues.RelationshipView{}, issues.ErrInvalidRelationship
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.RelationshipView{}, err
	}
	defer rollbackNoteWrite(tx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	view, err := readRelationshipForRemoval(ctx, tx, cte, args, draft.IssueID, draft.RelationshipID)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	pair, err := issues.NewRelationshipPair(view.IssueID, view.PeerIssueID, view.Kind)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	cte, args, err = r.lockRelationshipPair(ctx, tx, actor, pair)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	current, err := readRelationshipForRemoval(ctx, tx, cte, args, draft.IssueID, draft.RelationshipID)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	if current.PeerIssueID != view.PeerIssueID {
		return issues.RelationshipView{}, issues.ErrRelationshipUnavailable
	}
	if current.Version != draft.Version {
		return issues.RelationshipView{}, issues.ErrRelationshipStale
	}
	pair, err = issues.NewRelationshipPair(current.IssueID, current.PeerIssueID, current.Kind)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	removed, err := tx.Exec(ctx, `DELETE FROM issue_relationships
		WHERE relationship_id=$1::uuid AND source_issue_id=$2::uuid AND target_issue_id=$3::uuid AND relationship_version=$4`,
		current.ID, pair.First, pair.Second, current.Version)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	if removed.RowsAffected() != 1 {
		return issues.RelationshipView{}, issues.ErrRelationshipStale
	}
	if err := recordRelationshipChange(ctx, tx, current.ID, actor, "remove", pair, &pair, nil); err != nil {
		return issues.RelationshipView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.RelationshipView{}, err
	}
	return current, nil
}

func (r *IssueReader) lockRelationshipPair(ctx context.Context, tx pgx.Tx, actor string, pair issues.RelationshipPair) (string, []any, error) {
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return "", nil, err
	}
	rows, err := tx.Query(ctx, cte+`SELECT parent.id::text FROM issues parent
		JOIN authorized_issues visible ON visible.id=parent.id
		WHERE parent.id IN ($4::uuid,$5::uuid) ORDER BY parent.id FOR UPDATE OF parent`, append(args, pair.First, pair.Second)...)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	var locked []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", nil, err
		}
		locked = append(locked, id)
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	if len(locked) != 2 || locked[0] != pair.First || locked[1] != pair.Second {
		return "", nil, issues.ErrRelationshipUnavailable
	}
	// Rebuild project access once the lock has waited for any preceding issue change.
	return r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
}

func saveRelationshipPair(ctx context.Context, tx pgx.Tx, actor string, pair issues.RelationshipPair, validate func(context.Context, pgx.Tx) error) (relationshipRecord, error) {
	result := relationshipRecord{pair: pair}
	previous := pair
	err := tx.QueryRow(ctx, `SELECT relationship_id::text, relationship_type, relationship_version FROM issue_relationships
		WHERE source_issue_id=$1::uuid AND target_issue_id=$2::uuid`, pair.First, pair.Second).
		Scan(&result.id, &previous.Kind, &result.version)
	missing := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !missing {
		return relationshipRecord{}, err
	}
	if validate != nil {
		if err := validate(ctx, tx); err != nil {
			return relationshipRecord{}, err
		}
		if !missing && previous.Kind != pair.Kind {
			return relationshipRecord{}, issues.ErrRelationshipConflict
		}
	}
	switch {
	case missing:
		err = tx.QueryRow(ctx, `INSERT INTO issue_relationships
			(source_issue_id,target_issue_id,relationship_type,relationship_id,relationship_version)
			VALUES ($1::uuid,$2::uuid,$3,gen_random_uuid(),1) RETURNING relationship_id::text,relationship_version`,
			pair.First, pair.Second, pair.Kind).Scan(&result.id, &result.version)
		if err == nil {
			err = recordRelationshipChange(ctx, tx, result.id, actor, "add", pair, nil, &pair)
		}
	case previous.Kind == pair.Kind:
		return result, nil
	default:
		err = tx.QueryRow(ctx, `UPDATE issue_relationships SET relationship_type=$2, relationship_version=relationship_version+1
			WHERE relationship_id=$1::uuid RETURNING relationship_version`, result.id, pair.Kind).Scan(&result.version)
		if err == nil {
			err = recordRelationshipChange(ctx, tx, result.id, actor, "replace", pair, &previous, &pair)
		}
	}
	if err != nil {
		return relationshipRecord{}, err
	}
	return result, nil
}

func recordRelationshipChange(ctx context.Context, tx pgx.Tx, relationshipID, actor, action string, pair issues.RelationshipPair, previous, next *issues.RelationshipPair) error {
	var at time.Time
	if err := tx.QueryRow(ctx, `SELECT statement_timestamp()`).Scan(&at); err != nil {
		return err
	}
	for _, endpoint := range []struct{ issue, peer string }{{pair.First, pair.Second}, {pair.Second, pair.First}} {
		if _, err := tx.Exec(ctx, `INSERT INTO issue_rehearsal_relationship_history
			(relationship_id,issue_id,peer_issue_id,actor_id,action,previous_kind,next_kind,created_at)
			VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$5,$6,$7,$8)`, relationshipID, endpoint.issue, endpoint.peer,
			actor, action, relationshipHistoryKind(previous, endpoint.issue), relationshipHistoryKind(next, endpoint.issue), at); err != nil {
			return err
		}
		if err := touchNoteIssue(ctx, tx, endpoint.issue, at); err != nil {
			return err
		}
	}
	return nil
}

func relationshipHistoryKind(pair *issues.RelationshipPair, issueID string) *int {
	if pair == nil {
		return nil
	}
	kind, _ := pair.KindAt(issueID)
	value := int(kind)
	return &value
}
