package postgres

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
)

// WorkflowStore persists and evaluates canonical workflow policies in PostgreSQL.
// SR-372-0 / SR-373-0
type WorkflowStore struct {
	pool *pgxpool.Pool
}

func NewWorkflow(pool *pgxpool.Pool) *WorkflowStore {
	return &WorkflowStore{pool: pool}
}

func (s *WorkflowStore) ReadEffective(ctx context.Context, projectID string) (issues.EffectiveWorkflow, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.EffectiveWorkflow{}, err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		SELECT scope, transitions, update_threshold, resolve_threshold, close_threshold
		FROM workflow_policies
		WHERE scope IN ('', $1)`, projectID)
	if err != nil {
		return issues.EffectiveWorkflow{}, err
	}
	defer rows.Close()

	var sitePolicy, projPolicy *issues.WorkflowPolicy
	for rows.Next() {
		var scope string
		var raw []byte
		var p issues.WorkflowPolicy
		if err := rows.Scan(&scope, &raw, &p.UpdateThreshold, &p.ResolveThreshold, &p.CloseThreshold); err != nil {
			return issues.EffectiveWorkflow{}, err
		}
		if err := json.Unmarshal(raw, &p.Transitions); err != nil {
			return issues.EffectiveWorkflow{}, err
		}
		if scope == projectID && projectID != "" {
			cp := p
			projPolicy = &cp
		} else if scope == "" {
			cp := p
			sitePolicy = &cp
		}
	}
	if err := rows.Err(); err != nil {
		return issues.EffectiveWorkflow{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.EffectiveWorkflow{}, err
	}
	if projPolicy != nil {
		return issues.EffectiveWorkflow{Policy: *projPolicy, Provenance: "project"}, nil
	}
	if sitePolicy != nil {
		return issues.EffectiveWorkflow{Policy: *sitePolicy, Provenance: "site"}, nil
	}
	return issues.EffectiveWorkflow{Policy: issues.DefaultWorkflowPolicy(), Provenance: "default"}, nil
}

func (s *WorkflowStore) UpdatePolicy(ctx context.Context, projectID string, policy issues.WorkflowPolicy) error {
	if err := issues.ValidateWorkflowPolicy(policy); err != nil {
		return err
	}
	raw, err := json.Marshal(policy.Transitions)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO workflow_policies (scope, transitions, update_threshold, resolve_threshold, close_threshold)
		VALUES ($1, $2::jsonb, $3, $4, $5)
		ON CONFLICT (scope) DO UPDATE SET
			transitions = EXCLUDED.transitions,
			update_threshold = EXCLUDED.update_threshold,
			resolve_threshold = EXCLUDED.resolve_threshold,
			close_threshold = EXCLUDED.close_threshold`,
		projectID, raw, policy.UpdateThreshold, policy.ResolveThreshold, policy.CloseThreshold)
	return err
}

func (s *WorkflowStore) RestoreDefault(ctx context.Context, projectID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM workflow_policies WHERE scope = $1`, projectID)
	return err
}
