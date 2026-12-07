package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"mantisbtmodern.local/pilot/internal/triage"
	triagepostgres "mantisbtmodern.local/pilot/internal/triage/postgres"
)

const (
	triageRunPromptCanary = "Synthetic source description canary: raw text must never appear in a run."
	triageRunTitleCanary  = "Synthetic source title canary"
)

type triageRunDB struct {
	filterDB
	runs     triage.RunStore
	source   triage.IssueRef
	original triage.IssueRef
}

func openTriageRunDB(t *testing.T) triageRunDB {
	t.Helper()
	path := os.Getenv("MANTIS_TRIAGE_RUN_FIXTURE_SQL")
	if path == "" {
		t.Skip("set MANTIS_TRIAGE_RUN_FIXTURE_SQL to the disposable triage run fixture SQL")
	}
	base := openFilterDB(t)
	sql, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	base.exec(t, string(sql))
	base.issue(t, 721, firstActor, triageRunTitleCanary, triageRunPromptCanary, "", "", "new", "public")
	base.issue(t, 722, secondActor, "Synthetic candidate issue", "Synthetic candidate facts", "", "", "new", "public")
	base.exec(t, `INSERT INTO triage_rehearsal_projects (project_id,enabled,version) VALUES ($1,true,1)`, pilotProject)
	db := triageRunDB{
		filterDB: base, runs: triagepostgres.NewRunStore(base.pool),
		source:   triage.IssueRef{ID: workspaceFixtureID(721), ProjectID: pilotProject, Revision: strings.Repeat("a", 64)},
		original: triage.IssueRef{ID: workspaceFixtureID(722), ProjectID: pilotProject, Revision: strings.Repeat("b", 64)},
	}
	before := db.issueSnapshot(t)
	t.Cleanup(func() {
		if after := db.issueSnapshot(t); after != before {
			t.Error("triage run store changed Issues data")
		}
		db.checkRestrictedStorage(t)
	})
	return db
}

func (db triageRunDB) issueSnapshot(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var digest string
	if err := db.admin.QueryRow(ctx, `SELECT md5(jsonb_build_object(
		'issues',(SELECT jsonb_agg(to_jsonb(item) ORDER BY item.id) FROM issues item),
		'history',(SELECT jsonb_agg(to_jsonb(item) ORDER BY item.id) FROM issue_history item),
		'relationships',(SELECT jsonb_agg(to_jsonb(item) ORDER BY item.source_issue_id,item.target_issue_id,item.relationship_type) FROM issue_relationships item),
		'notes',(SELECT jsonb_agg(to_jsonb(item) ORDER BY item.id) FROM issue_notes item),
		'receipts',(SELECT jsonb_agg(to_jsonb(item) ORDER BY item.actor_id,item.project_id,item.submission_key) FROM issue_submission_receipts item)
	)::text)`).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	return digest
}

func (db triageRunDB) checkRestrictedStorage(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var cols []string
	if err := db.admin.QueryRow(ctx, `SELECT array_agg(column_name::text ORDER BY column_name)
		FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='triage_rehearsal_runs'`).Scan(&cols); err != nil {
		t.Fatal(err)
	}
	allowed := []string{"actor_id", "created_at", "expires_at", "generation", "id", "lease_until", "original_issue_id",
		"original_revision", "policy_version", "project_id", "reason", "request_key", "source_issue_id", "source_revision", "status"}
	if !slices.Equal(cols, allowed) {
		t.Errorf("unexpected run storage columns %v (want %v)", cols, allowed)
	}
	var contents string
	if err := db.admin.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(run))::text,'[]') FROM triage_rehearsal_runs run`).Scan(&contents); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{triageRunTitleCanary, triageRunPromptCanary, "Synthetic candidate facts"} {
		if strings.Contains(contents, forbidden) {
			t.Error("triage run persistence contains raw evidence text")
		}
	}
}

func (db triageRunDB) expectRunCount(t *testing.T, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got int
	if err := db.admin.QueryRow(ctx, `SELECT count(*) FROM triage_rehearsal_runs`).Scan(&got); err != nil || got != want {
		t.Fatalf("durable run count = %d, error %v, want %d", got, err, want)
	}
}

func (db triageRunDB) create(t *testing.T, ctx context.Context, actor, key string) triage.Run {
	t.Helper()
	run, err := db.runs.Create(ctx, actor, key, db.source)
	if err != nil || run.ID == "" || run.Actor != actor || run.Status != triage.RunPending || run.Source != db.source || run.PolicyVersion < 1 {
		t.Fatalf("create = %+v, %v", run, err)
	}
	return run
}

func (db triageRunDB) proposal() triage.Outcome {
	return triage.Outcome{Source: db.source, Original: &db.original, Reason: "similar_failure"}
}

func TestTriageRunStorePostgres(t *testing.T) {
	t.Run("idempotency_and_backlog", testTriageRunIdempotency)
	t.Run("lease_reclaim_and_expiry", testTriageRunLeaseRecovery)
	t.Run("expiry_while_waiting_for_run_lock", testTriageRunExpiryDuringLock)
	t.Run("switch_and_generation", testTriageRunSwitch)
}

func testTriageRunIdempotency(t *testing.T) {
	db := openTriageRunDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	type creation struct {
		run triage.Run
		err error
	}
	const requests = 8
	ready := make(chan struct{})
	created := make(chan creation, requests)
	for n := 0; n < requests; n++ {
		go func() {
			<-ready
			run, err := db.runs.Create(ctx, firstActor, "same-run", db.source)
			created <- creation{run, err}
		}()
	}
	close(ready)
	var first triage.Run
	for n := 0; n < requests; n++ {
		result := <-created
		if result.err != nil || result.run.ID == "" || result.run.Status != triage.RunPending || result.run.Actor != firstActor || result.run.Source != db.source {
			t.Fatalf("same-key request = %+v", result)
		}
		if n == 0 {
			first = result.run
		} else if result.run.ID != first.ID {
			t.Fatalf("concurrent requests returned distinct IDs %s and %s", first.ID, result.run.ID)
		}
	}
	db.expectRunCount(t, 1)
	if run, err := db.runs.Find(ctx, secondActor, first.ID); !errors.Is(err, triage.ErrUnavailable) || run.ID != "" {
		t.Fatalf("another actor's direct run lookup = %+v, %v", run, err)
	}
	changed := db.source
	changed.Revision = strings.Repeat("c", 64)
	if run, err := db.runs.Create(ctx, firstActor, "same-run", changed); err != nil || run.ID != first.ID || run.Source.Revision != first.Source.Revision {
		t.Fatalf("same-key changed evidence = %+v, %v", run, err)
	}
	second := db.create(t, ctx, firstActor, "distinct-key")
	third := db.create(t, ctx, firstActor, "another-key")
	if second.ID == first.ID || third.ID == first.ID || second.ID == third.ID {
		t.Fatal("fresh keys must allocate distinct runs")
	}
	if _, err := db.runs.Create(ctx, firstActor, "fourth-key", db.source); !errors.Is(err, triage.ErrReviewLimit) {
		t.Fatalf("actor threshold = %v", err)
	}
	if retried := db.create(t, ctx, firstActor, "same-run"); retried.ID != first.ID {
		t.Fatal("existing request did not survive a full actor backlog")
	}
	if isolated := db.create(t, ctx, secondActor, "same-run"); isolated.ID == first.ID {
		t.Fatal("request-key identity was shared across actors")
	}
	for n := 0; n < 16; n++ {
		db.create(t, ctx, fmt.Sprintf("triage-smoke-distinct-actor-%d", n), "one-run")
	}
	if _, err := db.runs.Create(ctx, "triage-smoke-extra-actor", "over-project-limit", db.source); !errors.Is(err, triage.ErrReviewLimit) {
		t.Fatalf("project threshold = %v", err)
	}
	if retried := db.create(t, ctx, firstActor, "same-run"); retried.ID != first.ID {
		t.Fatal("existing request did not survive a full project backlog")
	}
	db.expectRunCount(t, 20)
}

func testTriageRunLeaseRecovery(t *testing.T) {
	db := openTriageRunDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	created := db.create(t, ctx, firstActor, "lease-control")
	first, ok, err := db.runs.Claim(ctx)
	if err != nil || !ok || first.ID != created.ID || first.Status != triage.RunWorking || first.Generation < 1 {
		t.Fatalf("first lease = %+v, %t, %v", first, ok, err)
	}
	if run, ok, err := db.runs.Claim(ctx); err != nil || ok || run.ID != "" {
		t.Fatalf("already-leased work = %+v, %t, %v", run, ok, err)
	}
	db.exec(t, `UPDATE triage_rehearsal_runs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1::uuid`, first.ID)
	if finished, err := db.runs.Finish(ctx, first, triage.RunProposal, db.proposal()); err != nil || finished {
		t.Fatalf("expired lease finalized = %t, %v", finished, err)
	}
	reclaimed, ok, err := db.runs.Claim(ctx)
	if err != nil || !ok || reclaimed.ID != first.ID || reclaimed.Status != triage.RunWorking || reclaimed.Generation != first.Generation+1 {
		t.Fatalf("reclaimed lease = %+v, %t, %v", reclaimed, ok, err)
	}
	if finished, err := db.runs.Finish(ctx, first, triage.RunProposal, db.proposal()); err != nil || finished {
		t.Fatalf("superseded generation finalized = %t, %v", finished, err)
	}
	wrongActor := reclaimed
	wrongActor.Actor = secondActor
	if finished, err := db.runs.Finish(ctx, wrongActor, triage.RunProposal, db.proposal()); err != nil || finished {
		t.Fatalf("another actor finalized the worker's lease = %t, %v", finished, err)
	}
	if finished, err := db.runs.Finish(ctx, reclaimed, triage.RunProposal, db.proposal()); err != nil || !finished {
		t.Fatalf("current generation finalization = %t, %v", finished, err)
	}
	if finished, err := db.runs.Finish(ctx, reclaimed, triage.RunProposal, db.proposal()); err != nil || finished {
		t.Fatalf("duplicate finalization = %t, %v", finished, err)
	}
	visible, err := db.runs.Find(ctx, firstActor, created.ID)
	if err != nil || visible.Status != triage.RunProposal || visible.Original == nil || *visible.Original != db.original || visible.Reason != "similar_failure" {
		t.Fatalf("durable proposal = %+v, %v", visible, err)
	}
	if run, err := db.runs.Find(ctx, secondActor, created.ID); !errors.Is(err, triage.ErrUnavailable) || run.ID != "" {
		t.Fatalf("another actor's finalized lookup = %+v, %v", run, err)
	}
	db.exec(t, `UPDATE triage_rehearsal_runs SET created_at=clock_timestamp()-interval '2 minutes',
		expires_at=clock_timestamp()-interval '1 minute' WHERE id=$1::uuid`, created.ID)
	assertStaleTriageRun(t, ctx, db, firstActor, created.ID)
	if run, ok, err := db.runs.Claim(ctx); err != nil || ok || run.ID != "" {
		t.Fatalf("expired outcome reclaimed = %+v, %t, %v", run, ok, err)
	}
	var scrubbed bool
	if err := db.admin.QueryRow(ctx, `SELECT status='stale' AND original_issue_id IS NULL
		AND original_revision IS NULL AND reason='' FROM triage_rehearsal_runs WHERE id=$1::uuid`, created.ID).Scan(&scrubbed); err != nil || !scrubbed {
		t.Fatalf("expired proposal evidence was not scrubbed from storage: %t, %v", scrubbed, err)
	}
	db.expectRunCount(t, 1)
}

func testTriageRunExpiryDuringLock(t *testing.T) {
	db := openTriageRunDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	created := db.create(t, ctx, firstActor, "blocked-finish")
	lease, ok, err := db.runs.Claim(ctx)
	if err != nil || !ok || lease.ID != created.ID {
		t.Fatalf("lease = %+v, %t, %v", lease, ok, err)
	}
	leaseGuard, err := db.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer leaseGuard.Rollback(ctx)
	if _, err := leaseGuard.Exec(ctx, `SELECT id FROM triage_rehearsal_runs WHERE id=$1::uuid FOR UPDATE`, lease.ID); err != nil {
		t.Fatal(err)
	}
	observer, err := pgx.ConnectConfig(ctx, db.admin.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	type finished struct {
		published bool
		err       error
	}
	result := make(chan finished, 1)
	go func() {
		published, err := db.runs.Finish(ctx, lease, triage.RunProposal, db.proposal())
		result <- finished{published, err}
	}()
	for {
		var waiting bool
		if err := observer.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE $1::integer=ANY(pg_blocking_pids(pid)))`, db.admin.PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case premature := <-result:
			t.Fatalf("finalization did not wait for locked run: %+v", premature)
		case <-time.After(25 * time.Millisecond):
		}
	}
	// Let the existing lease expire while holding a row lock without changing the row.
	if _, err := leaseGuard.Exec(ctx, `SELECT pg_sleep(GREATEST(0,
		extract(epoch FROM ($1::timestamptz-clock_timestamp())))+0.03)`, lease.LeaseUntil); err != nil {
		t.Fatal(err)
	}
	if err := leaseGuard.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case done := <-result:
		if done.err != nil || done.published {
			t.Fatalf("lease expiring during lock wait published = %t, %v", done.published, done.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func testTriageRunSwitch(t *testing.T) {
	db := openTriageRunDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	before := db.create(t, ctx, firstActor, "before-switch")
	claimed, ok, err := db.runs.Claim(ctx)
	if err != nil || !ok || claimed.ID != before.ID {
		t.Fatalf("before-switch lease = %+v, %t, %v", claimed, ok, err)
	}
	pending := db.create(t, ctx, firstActor, "before-switch-pending")
	db.exec(t, `UPDATE triage_rehearsal_projects SET enabled=false WHERE project_id=$1::uuid`, pilotProject)
	if version, err := db.runs.PolicyVersion(ctx, pilotProject); err != nil || version != 0 {
		t.Fatalf("disabled policy version = %d, %v", version, err)
	}
	if finished, err := db.runs.Finish(ctx, claimed, triage.RunProposal, db.proposal()); err != nil || finished {
		t.Fatalf("disabled policy finalized = %t, %v", finished, err)
	}
	if _, err := db.runs.Create(ctx, firstActor, "while-disabled", db.source); !errors.Is(err, triage.ErrUnavailable) {
		t.Fatalf("disabled policy accepted new run: %v", err)
	}
	assertStaleTriageRun(t, ctx, db, firstActor, before.ID)
	assertStaleTriageRun(t, ctx, db, firstActor, pending.ID)
	if run, ok, err := db.runs.Claim(ctx); err != nil || ok || run.ID != "" {
		t.Fatalf("disabled work reclaimed = %+v, %t, %v", run, ok, err)
	}
	db.exec(t, `UPDATE triage_rehearsal_projects SET enabled=true WHERE project_id=$1::uuid`, pilotProject)
	version, err := db.runs.PolicyVersion(ctx, pilotProject)
	if err != nil || version <= before.PolicyVersion {
		t.Fatalf("re-enabled policy did not advance: %d, %v", version, err)
	}
	assertStaleTriageRun(t, ctx, db, firstActor, before.ID)
	assertStaleTriageRun(t, ctx, db, firstActor, pending.ID)
	if run, ok, err := db.runs.Claim(ctx); err != nil || ok || run.ID != "" {
		t.Fatalf("previous policy work revived = %+v, %t, %v", run, ok, err)
	}
	if finished, err := db.runs.Finish(ctx, claimed, triage.RunProposal, db.proposal()); err != nil || finished {
		t.Fatalf("previous worker finalized after re-enable = %t, %v", finished, err)
	}
	if replay, err := db.runs.Create(ctx, firstActor, "before-switch", db.source); err != nil || replay.ID != before.ID ||
		replay.Status != triage.RunStale || replay.Original != nil || replay.Reason != "" {
		t.Fatalf("previous request key revived work after re-enable: %+v, %v", replay, err)
	}
	newRun := db.create(t, ctx, firstActor, "new-after-enable")
	if newRun.PolicyVersion != version || newRun.ID == before.ID || newRun.ID == pending.ID {
		t.Fatalf("new-policy run = %+v", newRun)
	}
	if run, ok, err := db.runs.Claim(ctx); err != nil || !ok || run.ID != newRun.ID || run.PolicyVersion != version {
		t.Fatalf("new-policy lease = %+v, %t, %v", run, ok, err)
	}
	db.expectRunCount(t, 3)
}

func assertStaleTriageRun(t *testing.T, ctx context.Context, db triageRunDB, actor, id string) {
	t.Helper()
	stale, err := db.runs.Find(ctx, actor, id)
	if err != nil || stale.ID != id || stale.Status != triage.RunStale || stale.Original != nil || stale.Reason != "" {
		t.Fatalf("stale run = %+v, %v", stale, err)
	}
}
