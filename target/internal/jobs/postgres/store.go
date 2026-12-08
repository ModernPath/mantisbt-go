// Package postgres keeps the scheduled job leases and runs in PostgreSQL
// (migration 0016_scheduled_jobs.sql). Times come from the database clock.
package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/jobs"
)

// Store implements jobs.Store on the runtime pool.
type Store struct{ pool *pgxpool.Pool }

var _ jobs.Store = (*Store)(nil)

// New returns a store on the runtime pool.
func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// takeLease inserts the job's lease row, or takes the existing one only
// while the job is due. PostgreSQL locks the conflicting row and evaluates
// the WHERE on its latest committed version, so judging the job due and
// taking its lease are one atomic step: a runner whose take waits for
// another runner's take or finish sees that runner's committed lease.
// SR-386 c:a4e7d380, c:bd679a62 the due rule: a job is due unless its latest
// attempt finished ok and started less than one interval ago, or is still
// running within its lease. SR-386 c:d0547f89 an expired unfinished lease is
// taken over with the next attempt number.
const takeLease = `INSERT INTO scheduled_job_leases AS lease (job, attempt, runner, started_at, lease_until)
VALUES ($1, 1, $2, now(), now() + $4::bigint * interval '1 microsecond')
ON CONFLICT (job) DO UPDATE SET attempt = lease.attempt + 1, runner = EXCLUDED.runner,
	started_at = EXCLUDED.started_at, lease_until = EXCLUDED.lease_until,
	finished_at = NULL, outcome = NULL, category = NULL
WHERE NOT (
	(lease.finished_at IS NOT NULL AND lease.outcome = 'ok' AND lease.started_at > now() - $3::bigint * interval '1 microsecond')
	OR (lease.finished_at IS NULL AND lease.lease_until > now())
)
RETURNING attempt, started_at, lease_until`

// Take takes the job's lease when it is due and records the new attempt as
// running, in one short READ COMMITTED transaction. The earlier attempt of a
// lease taken over is recorded as abandoned in the same transaction.
func (s *Store) Take(ctx context.Context, job, runner string, interval, lease time.Duration) (jobs.Attempt, bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return jobs.Attempt{}, false, errors.New("could not begin the job lease transaction")
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var attempt jobs.Attempt
	err = tx.QueryRow(ctx, takeLease, job, runner, interval.Microseconds(), lease.Microseconds()).Scan(&attempt.Number, &attempt.Started, &attempt.LeaseEnd)
	if errors.Is(err, pgx.ErrNoRows) {
		return jobs.Attempt{}, false, nil
	}
	if err != nil {
		return jobs.Attempt{}, false, errors.New("could not take the job lease")
	}
	// SR-386 c:d0547f89 the earlier attempt that never finished is abandoned.
	if _, err := tx.Exec(ctx, `UPDATE scheduled_job_runs SET outcome = 'abandoned', finished_at = now()
		WHERE job = $1 AND attempt < $2 AND outcome = 'running'`, job, attempt.Number); err != nil {
		return jobs.Attempt{}, false, errors.New("could not record the abandoned job attempt")
	}
	// SR-387 c:e014915c the attempt: job, number, runner, start and lease end.
	if _, err := tx.Exec(ctx, `INSERT INTO scheduled_job_runs (job, attempt, runner, started_at, lease_until, outcome)
		VALUES ($1, $2, $3, $4, $5, 'running')`, job, attempt.Number, runner, attempt.Started, attempt.LeaseEnd); err != nil {
		return jobs.Attempt{}, false, errors.New("could not record the job attempt")
	}
	if err := tx.Commit(ctx); err != nil {
		return jobs.Attempt{}, false, errors.New("could not commit the job lease")
	}
	return attempt, true, nil
}

// Finish records the attempt's outcome on its lease row and run row in one
// transaction, only while the lease row still holds that attempt; that ends
// the lease. category is empty for ok.
// SR-387 c:e014915c the finish time and outcome.
func (s *Store) Finish(ctx context.Context, job string, attempt int, category, message string) error {
	outcome, failure := "ok", any(nil)
	if category != "" {
		outcome, failure = "failed", category
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return errors.New("could not begin the job finish transaction")
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	tag, err := tx.Exec(ctx, `UPDATE scheduled_job_leases SET finished_at = now(), outcome = $3, category = $4
		WHERE job = $1 AND attempt = $2 AND finished_at IS NULL`, job, attempt, outcome, failure)
	if err != nil {
		return errors.New("could not record the job lease finish")
	}
	if tag.RowsAffected() == 1 {
		if _, err := tx.Exec(ctx, `UPDATE scheduled_job_runs SET finished_at = now(), outcome = $3, category = $4, message = $5
			WHERE job = $1 AND attempt = $2 AND outcome = 'running'`, job, attempt, outcome, failure, message); err != nil {
			return errors.New("could not record the job attempt finish")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return errors.New("could not commit the job finish")
	}
	return nil
}

// States returns each job's lease row and the database time, read in one
// snapshot.
func (s *Store) States(ctx context.Context) (map[string]jobs.State, time.Time, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, time.Time{}, errors.New("could not read the job leases")
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return nil, time.Time{}, errors.New("could not read the job leases")
	}
	rows, err := tx.Query(ctx, `SELECT job, attempt, runner, started_at, lease_until, finished_at,
		COALESCE(outcome, ''), COALESCE(category, '') FROM scheduled_job_leases`)
	if err != nil {
		return nil, time.Time{}, errors.New("could not read the job leases")
	}
	states := map[string]jobs.State{}
	for rows.Next() {
		var state jobs.State
		if err := rows.Scan(&state.Job, &state.Attempt, &state.Runner, &state.Started, &state.LeaseEnd,
			&state.Finished, &state.Outcome, &state.Category); err != nil {
			rows.Close()
			return nil, time.Time{}, errors.New("could not read the job leases")
		}
		states[state.Job] = state
	}
	if rows.Err() != nil {
		return nil, time.Time{}, errors.New("could not read the job leases")
	}
	return states, now, nil
}
