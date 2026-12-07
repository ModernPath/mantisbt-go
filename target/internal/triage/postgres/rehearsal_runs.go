package postgres

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/triage"
)

const (
	triageActorQueueLimit   = 3
	triageProjectQueueLimit = 20
)

var (
	triageRequestKey  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	triageRunRevision = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type RunStore struct {
	pool *pgxpool.Pool
}

func NewRunStore(pool *pgxpool.Pool) *RunStore {
	return &RunStore{pool: pool}
}

var _ triage.RunStore = (*RunStore)(nil)

func (s *RunStore) PolicyVersion(ctx context.Context, projectID string) (int64, error) {
	if !issues.ValidID(projectID) {
		return 0, nil
	}
	var version int64
	err := s.pool.QueryRow(ctx, `SELECT version FROM triage_rehearsal_projects
		WHERE project_id=$1::uuid AND enabled`, projectID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return version, err
}

func (s *RunStore) Create(ctx context.Context, actor, key string, source triage.IssueRef) (triage.Run, error) {
	if strings.TrimSpace(actor) == "" || !triageRequestKey.MatchString(key) || !validRunRef(source) {
		return triage.Run{}, triage.ErrInvalidRequest
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return triage.Run{}, err
	}
	defer tx.Rollback(ctx)
	version, err := lockRunPolicy(ctx, tx, source.ProjectID)
	if err != nil {
		return triage.Run{}, err
	}
	if version == 0 {
		return triage.Run{}, triage.ErrUnavailable
	}
	prior, err := scanRun(tx.QueryRow(ctx, `SELECT `+runColumns(runEffectiveStatus)+`
		FROM triage_rehearsal_runs r JOIN triage_rehearsal_projects p USING (project_id)
		WHERE r.actor_id=$1 AND r.source_issue_id=$2::uuid AND r.request_key=$3`, actor, source.ID, key))
	if err == nil {
		if prior.Source.ProjectID != source.ProjectID {
			return triage.Run{}, triage.ErrStale
		}
		if prior.Source.Revision != source.Revision {
			prior.Status, prior.Original, prior.Reason = triage.RunStale, nil, ""
		}
		if err := tx.Commit(ctx); err != nil {
			return triage.Run{}, err
		}
		return prior, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return triage.Run{}, err
	}
	var projectCount, actorCount int
	err = tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE actor_id=$3)
		FROM triage_rehearsal_runs
		WHERE project_id=$1::uuid AND policy_version=$2 AND expires_at>clock_timestamp()
			AND (status='pending' OR (status='working' AND (generation<3 OR lease_until>clock_timestamp())))`,
		source.ProjectID, version, actor).Scan(&projectCount, &actorCount)
	if err != nil {
		return triage.Run{}, err
	}
	if projectCount >= triageProjectQueueLimit || actorCount >= triageActorQueueLimit {
		return triage.Run{}, triage.ErrReviewLimit
	}
	created, err := scanRun(tx.QueryRow(ctx, `INSERT INTO triage_rehearsal_runs AS r
		(actor_id, project_id, source_issue_id, source_revision, request_key, policy_version)
		VALUES ($1,$2::uuid,$3::uuid,$4,$5,$6)
		ON CONFLICT (actor_id, source_issue_id, request_key) DO NOTHING
		RETURNING `+runColumns("r.status"), actor, source.ProjectID, source.ID, source.Revision, key, version))
	if errors.Is(err, pgx.ErrNoRows) {
		// Independently scoped project locks can see the same source UUID during a project move.
		return triage.Run{}, triage.ErrStale
	}
	if err != nil {
		return triage.Run{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return triage.Run{}, err
	}
	return created, nil
}

func (s *RunStore) Find(ctx context.Context, actor, id string) (triage.Run, error) {
	if strings.TrimSpace(actor) == "" || !issues.ValidID(id) {
		return triage.Run{}, triage.ErrUnavailable
	}
	run, err := scanRun(s.pool.QueryRow(ctx, `SELECT `+runColumns(runEffectiveStatus)+`
		FROM triage_rehearsal_runs r JOIN triage_rehearsal_projects p USING (project_id)
		WHERE r.actor_id=$1 AND r.id=$2::uuid`, actor, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return triage.Run{}, triage.ErrUnavailable
	}
	return run, err
}

func (s *RunStore) Claim(ctx context.Context) (triage.Run, bool, error) {
	run, err := scanRun(s.pool.QueryRow(ctx, `WITH moment AS MATERIALIZED (
		SELECT clock_timestamp() AS now
	), expired AS (
		SELECT r.id FROM triage_rehearsal_runs r CROSS JOIN moment
		WHERE (r.status<>'stale' AND r.expires_at<=moment.now)
			OR (r.status='working' AND r.generation=3 AND r.lease_until<=moment.now)
		ORDER BY r.created_at,r.id LIMIT 20 FOR UPDATE OF r SKIP LOCKED
	), settled AS (
		UPDATE triage_rehearsal_runs r
		SET status=CASE WHEN r.expires_at<=moment.now THEN 'stale' ELSE 'failed' END,
			lease_until=NULL, original_issue_id=NULL, original_revision=NULL, reason=''
		FROM expired CROSS JOIN moment WHERE r.id=expired.id
	), candidate AS (
		SELECT r.id FROM triage_rehearsal_runs r
		JOIN triage_rehearsal_projects p ON p.project_id=r.project_id AND p.enabled AND p.version=r.policy_version
		CROSS JOIN moment
		WHERE r.expires_at>moment.now
			AND (r.status='pending' OR (r.status='working' AND r.generation<3 AND r.lease_until<=moment.now))
		ORDER BY r.created_at,r.id LIMIT 1 FOR UPDATE OF r SKIP LOCKED
	)
	UPDATE triage_rehearsal_runs r
	SET status='working', generation=r.generation+1,
		lease_until=least(r.expires_at,clock_timestamp()+interval '8 seconds')
	FROM candidate WHERE r.id=candidate.id
	RETURNING `+runColumns("r.status")))
	if errors.Is(err, pgx.ErrNoRows) {
		return triage.Run{}, false, nil
	}
	return run, err == nil, err
}

func (s *RunStore) Finish(ctx context.Context, lease triage.Run, status triage.RunStatus, outcome triage.Outcome) (bool, error) {
	if !issues.ValidID(lease.ID) || !validRunRef(lease.Source) || lease.Generation < 1 || lease.PolicyVersion < 1 {
		return false, triage.ErrInvalidRequest
	}
	var originalID, originalRevision *string
	switch status {
	case triage.RunProposal:
		if outcome.Source != lease.Source || outcome.Original == nil || !validRunRef(*outcome.Original) ||
			outcome.Original.ID == lease.Source.ID || outcome.Original.ProjectID != lease.Source.ProjectID || outcome.Reason != "similar_failure" {
			return false, triage.ErrInvalidRequest
		}
		originalID, originalRevision = &outcome.Original.ID, &outcome.Original.Revision
	case triage.RunNoMatch, triage.RunFailed, triage.RunStale:
		if outcome.Original != nil || outcome.Reason != "" || (outcome.Source != (triage.IssueRef{}) && outcome.Source != lease.Source) {
			return false, triage.ErrInvalidRequest
		}
	default:
		return false, triage.ErrInvalidRequest
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	version, err := lockRunPolicy(ctx, tx, lease.Source.ProjectID)
	if err != nil || version != lease.PolicyVersion {
		return false, err
	}
	// Lock the run before the clock predicates so a wait cannot extend a lease.
	var lockedID string
	err = tx.QueryRow(ctx, `SELECT id::text FROM triage_rehearsal_runs
		WHERE id=$1::uuid AND actor_id=$2 AND project_id=$3::uuid FOR UPDATE`, lease.ID, lease.Actor, lease.Source.ProjectID).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	changed, err := tx.Exec(ctx, `UPDATE triage_rehearsal_runs
		SET status=$1, lease_until=NULL, original_issue_id=$2::uuid, original_revision=$3, reason=$4
		WHERE id=$5::uuid AND actor_id=$6 AND project_id=$7::uuid AND source_issue_id=$8::uuid AND source_revision=$9
			AND policy_version=$10 AND generation=$11 AND status='working'
			AND lease_until>clock_timestamp() AND expires_at>clock_timestamp()`,
		status, originalID, originalRevision, outcome.Reason, lease.ID, lease.Actor, lease.Source.ProjectID,
		lease.Source.ID, lease.Source.Revision, version, lease.Generation)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return changed.RowsAffected() == 1, nil
}

func validRunRef(ref triage.IssueRef) bool {
	return issues.ValidID(ref.ID) && issues.ValidID(ref.ProjectID) && triageRunRevision.MatchString(ref.Revision)
}

// The policy row serializes each project's queue accounting and its enable switch.
func lockRunPolicy(ctx context.Context, tx pgx.Tx, projectID string) (int64, error) {
	var version int64
	err := tx.QueryRow(ctx, `SELECT version FROM triage_rehearsal_projects
		WHERE project_id=$1::uuid AND enabled FOR UPDATE`, projectID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return version, err
}

const runEffectiveStatus = `CASE WHEN NOT p.enabled OR p.version<>r.policy_version OR r.expires_at<=clock_timestamp() THEN 'stale'
	WHEN r.status='working' AND r.generation=3 AND r.lease_until<=clock_timestamp() THEN 'failed'
	ELSE r.status END`

func runColumns(status string) string {
	return `r.id::text, r.actor_id, r.source_issue_id::text, r.project_id::text, r.source_revision, ` + status + `,
		r.original_issue_id::text, r.original_revision, r.reason, r.policy_version, r.generation, r.expires_at, r.lease_until`
}

func scanRun(row pgx.Row) (triage.Run, error) {
	var run triage.Run
	var originalID, originalRevision *string
	var lease *time.Time
	if err := row.Scan(&run.ID, &run.Actor, &run.Source.ID, &run.Source.ProjectID, &run.Source.Revision,
		&run.Status, &originalID, &originalRevision, &run.Reason, &run.PolicyVersion, &run.Generation, &run.ExpiresAt, &lease); err != nil {
		return triage.Run{}, err
	}
	if run.Status == triage.RunProposal && originalID != nil && originalRevision != nil {
		run.Original = &triage.IssueRef{ID: *originalID, ProjectID: run.Source.ProjectID, Revision: *originalRevision}
	} else {
		run.Reason = ""
	}
	if run.Status == triage.RunWorking && lease != nil {
		run.LeaseUntil = *lease
	}
	return run, nil
}
