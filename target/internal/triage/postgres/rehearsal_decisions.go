package postgres

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/triage"
)

type ReviewedDuplicateLinker interface {
	LinkReviewedDuplicate(context.Context, pgx.Tx, string, string, string, func(context.Context, pgx.Tx) error) (issues.RelationshipView, error)
}

type DecisionStore struct {
	pool      *pgxpool.Pool
	catalogue *Catalogue
	linker    ReviewedDuplicateLinker
}

func NewDecisionStore(pool *pgxpool.Pool, catalogue *Catalogue, linker ReviewedDuplicateLinker) *DecisionStore {
	return &DecisionStore{pool: pool, catalogue: catalogue, linker: linker}
}

var _ triage.Decisions = (*DecisionStore)(nil)

func (s *DecisionStore) State(ctx context.Context, actor, runID string) (triage.DecisionState, error) {
	if strings.TrimSpace(actor) == "" || !issues.ValidID(runID) {
		return triage.DecisionState{}, triage.ErrUnavailable
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return triage.DecisionState{}, err
	}
	defer tx.Rollback(ctx)
	record, err := readDecision(ctx, tx, actor, runID)
	if err != nil {
		return triage.DecisionState{}, err
	}
	if record.state.Choice != "" {
		if err := s.checkDecisionPair(ctx, tx, actor, record.state); err != nil {
			return triage.DecisionState{}, err
		}
	} else if err := s.checkProposal(ctx, tx, actor, record); err != nil {
		if errors.Is(err, triage.ErrUnavailable) {
			return triage.DecisionState{}, triage.ErrStale
		}
		return triage.DecisionState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return triage.DecisionState{}, err
	}
	return record.state, nil
}

func (s *DecisionStore) Decide(ctx context.Context, actor string, draft triage.DecisionDraft) (triage.DecisionState, error) {
	if strings.TrimSpace(actor) == "" || !issues.ValidID(draft.RunID) || !issues.ValidID(draft.ActionID) {
		return triage.DecisionState{}, triage.ErrUnavailable
	}
	if draft.Choice != triage.ApproveDuplicate && draft.Choice != triage.DismissProposal {
		return triage.DecisionState{}, triage.ErrInvalidRequest
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return triage.DecisionState{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockDecision(ctx, tx, actor, draft); err != nil {
		return triage.DecisionState{}, err
	}
	record, err := readDecision(ctx, tx, actor, draft.RunID)
	if err != nil {
		return triage.DecisionState{}, err
	}
	if record.state.Choice != "" {
		if err := s.checkDecisionPair(ctx, tx, actor, record.state); err != nil {
			return triage.DecisionState{}, err
		}
		if record.state.Choice != draft.Choice {
			return triage.DecisionState{}, triage.ErrDecisionConflict
		}
	} else {
		if err := s.recordDecision(ctx, tx, actor, &record, draft.Choice); err != nil {
			return triage.DecisionState{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return triage.DecisionState{}, err
	}
	return record.state, nil
}

// A scoped read establishes the project before any locks. Lock order matches the
// worker and Issues: project policy, run, then the two issue endpoints.
func lockDecision(ctx context.Context, tx pgx.Tx, actor string, draft triage.DecisionDraft) error {
	var projectID string
	lookup := `SELECT project_id::text FROM triage_rehearsal_runs
		WHERE actor_id=$1 AND id=$2::uuid AND action_id=$3::uuid`
	args := []any{actor, draft.RunID, draft.ActionID}
	if err := scanScopedDecision(tx.QueryRow(ctx, lookup, args...), &projectID); err != nil {
		return err
	}
	var lockedProject string
	if err := scanScopedDecision(tx.QueryRow(ctx, `SELECT project_id::text FROM triage_rehearsal_projects
		WHERE project_id=$1::uuid FOR UPDATE`, projectID), &lockedProject); err != nil {
		return err
	}
	return scanScopedDecision(tx.QueryRow(ctx, lookup+` AND project_id=$4::uuid FOR UPDATE`, append(args, projectID)...), &lockedProject)
}

func scanScopedDecision(row pgx.Row, target *string) error {
	err := row.Scan(target)
	if errors.Is(err, pgx.ErrNoRows) {
		return triage.ErrUnavailable
	}
	return err
}

type decisionRecord struct {
	state          triage.DecisionState
	source         triage.IssueRef
	original       triage.IssueRef
	status         triage.RunStatus
	policyCurrent  bool
	beforeDeadline bool
}

func readDecision(ctx context.Context, tx pgx.Tx, actor, runID string) (decisionRecord, error) {
	var record decisionRecord
	var originalID, originalRevision, decidedOriginalID, choice, relationshipID *string
	err := tx.QueryRow(ctx, `SELECT r.id::text, r.action_id::text, r.project_id::text, r.source_issue_id::text,
		r.source_revision, r.original_issue_id::text, r.original_revision, r.status,
		p.enabled AND p.version=r.policy_version, r.expires_at>clock_timestamp(),
		d.original_issue_id::text, d.choice, d.relationship_id::text
		FROM triage_rehearsal_runs r
		JOIN triage_rehearsal_projects p ON p.project_id=r.project_id
		LEFT JOIN triage_rehearsal_decisions d ON d.run_id=r.id AND d.actor_id=r.actor_id
		WHERE r.actor_id=$1 AND r.id=$2::uuid`, actor, runID).Scan(
		&record.state.RunID, &record.state.ActionID, &record.state.ProjectID, &record.state.SourceIssue,
		&record.source.Revision, &originalID, &originalRevision, &record.status, &record.policyCurrent,
		&record.beforeDeadline, &decidedOriginalID, &choice, &relationshipID)
	if errors.Is(err, pgx.ErrNoRows) {
		return decisionRecord{}, triage.ErrUnavailable
	}
	if err != nil {
		return decisionRecord{}, err
	}
	record.source.ID, record.source.ProjectID = record.state.SourceIssue, record.state.ProjectID
	if originalID != nil && originalRevision != nil {
		record.original = triage.IssueRef{ID: *originalID, ProjectID: record.state.ProjectID, Revision: *originalRevision}
		record.state.OriginalIssue = *originalID
	}
	if choice != nil && decidedOriginalID != nil {
		record.state.Choice = triage.DecisionChoice(*choice)
		record.state.OriginalIssue = *decidedOriginalID
		if relationshipID != nil {
			record.state.RelationshipID = *relationshipID
		}
	}
	return record, nil
}

func (s *DecisionStore) checkDecisionPair(ctx context.Context, tx pgx.Tx, actor string, state triage.DecisionState) error {
	readable, err := s.catalogue.PairReadableIn(ctx, tx, actor, state.ProjectID, state.SourceIssue, state.OriginalIssue)
	if err == nil && !readable {
		return triage.ErrUnavailable
	}
	return err
}

func (s *DecisionStore) checkProposal(ctx context.Context, tx pgx.Tx, actor string, record decisionRecord) error {
	if !record.policyCurrent || !record.beforeDeadline || record.status == triage.RunStale {
		return triage.ErrStale
	}
	if record.status != triage.RunProposal || record.original == (triage.IssueRef{}) {
		return triage.ErrUnavailable
	}
	return s.checkDecisionEvidence(ctx, tx, actor, record)
}

func (s *DecisionStore) checkDecisionEvidence(ctx context.Context, tx pgx.Tx, actor string, record decisionRecord) error {
	if err := s.checkDecisionPair(ctx, tx, actor, record.state); err != nil {
		return err
	}
	current, err := s.catalogue.CurrentIn(ctx, tx, actor, record.source, []triage.IssueRef{record.original})
	if err == nil && !current {
		return triage.ErrStale
	}
	return err
}

func (s *DecisionStore) recordDecision(ctx context.Context, tx pgx.Tx, actor string, record *decisionRecord, choice triage.DecisionChoice) error {
	if err := s.checkProposal(ctx, tx, actor, *record); err != nil {
		return err
	}
	if choice == triage.ApproveDuplicate {
		view, err := s.linker.LinkReviewedDuplicate(ctx, tx, actor, record.state.SourceIssue, record.state.OriginalIssue,
			func(ctx context.Context, tx pgx.Tx) error {
				return s.checkDecisionEvidence(ctx, tx, actor, *record)
			})
		switch {
		case errors.Is(err, issues.ErrRelationshipUnavailable), errors.Is(err, issues.ErrRelationshipForbidden):
			return triage.ErrUnavailable
		case errors.Is(err, issues.ErrRelationshipConflict), errors.Is(err, issues.ErrRelationshipStale):
			return triage.ErrDecisionConflict
		case err != nil:
			return err
		}
		record.state.RelationshipID = view.ID
	}
	// Recheck the database clock after any wait on the issue locks. A refusal here
	// rolls back the ordinary relationship command and its history with the receipt.
	inserted, err := tx.Exec(ctx, `INSERT INTO triage_rehearsal_decisions (run_id,actor_id,original_issue_id,original_revision,choice,relationship_id)
		SELECT r.id,r.actor_id,$3::uuid,$4,$5,NULLIF($6,'')::uuid FROM triage_rehearsal_runs r
		WHERE r.id=$1::uuid AND r.actor_id=$2 AND r.expires_at>clock_timestamp()`,
		record.state.RunID, actor, record.state.OriginalIssue, record.original.Revision, choice, record.state.RelationshipID)
	if err != nil {
		return err
	}
	if inserted.RowsAffected() != 1 {
		return triage.ErrStale
	}
	record.state.Choice = choice
	return nil
}
