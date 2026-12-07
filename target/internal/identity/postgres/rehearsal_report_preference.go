package postgres

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/projects"
)

type ReportChoiceReader interface {
	ReportChoicesIn(context.Context, pgx.Tx, string) ([]projects.ReportChoice, error)
}

type ReportPreferences struct {
	pool    *pgxpool.Pool
	choices ReportChoiceReader
}

func NewReportPreferences(pool *pgxpool.Pool, choices ReportChoiceReader) *ReportPreferences {
	return &ReportPreferences{pool: pool, choices: choices}
}

func (s *ReportPreferences) Choices(ctx context.Context, actor string) ([]projects.ReportChoice, string, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback(ctx)
	choices, err := s.choices.ReportChoicesIn(ctx, tx, actor)
	if err != nil {
		return nil, "", err
	}
	var preferred string
	err = tx.QueryRow(ctx, `SELECT project_id::text FROM report_rehearsal_preferences WHERE actor_id=$1`, actor).Scan(&preferred)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, "", err
	}
	return choices, preferred, nil
}

func (s *ReportPreferences) Select(ctx context.Context, actor, projectID string, makeDefault bool) error {
	if actor == "" || !id.IsCanonical(projectID) {
		return projects.ErrUnavailable
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if makeDefault {
		// The rehearsal fixture's authorization writers take this gate as well.
		_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('report-continuation-authority:' || current_schema()::text,0))`)
		if err != nil {
			return err
		}
	}
	choices, err := s.choices.ReportChoicesIn(ctx, tx, actor)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(choices, func(choice projects.ReportChoice) bool { return choice.ID == projectID && choice.Leaf })
	if index < 0 || (makeDefault && choices[index].TopLevelID == "") {
		return projects.ErrUnavailable
	}
	if makeDefault {
		_, err := tx.Exec(ctx, `INSERT INTO report_rehearsal_preferences (actor_id,project_id) VALUES ($1,$2::uuid)
			ON CONFLICT (actor_id) DO UPDATE SET project_id=excluded.project_id`, actor, choices[index].TopLevelID)
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
