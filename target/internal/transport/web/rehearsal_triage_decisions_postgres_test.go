package web

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/internal/triage"
	triagepostgres "mantisbtmodern.local/pilot/internal/triage/postgres"
)

type triageDecisionDB struct {
	filterDB
	reader    *issuepostgres.IssueReader
	catalogue *triagepostgres.Catalogue
	runs      triage.RunStore
	decisions triage.Decisions
	source    string
	original  string
}

func openTriageDecisionDB(t *testing.T) triageDecisionDB {
	t.Helper()
	var fixtures []string
	for _, key := range []string{"MANTIS_RELATIONSHIP_FIXTURE_SQL", "MANTIS_TRIAGE_RUN_FIXTURE_SQL", "MANTIS_TRIAGE_DECISION_FIXTURE_SQL"} {
		path := os.Getenv(key)
		if path == "" {
			t.Skipf("set %s to the disposable fixture SQL", key)
		}
		sql, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fixtures = append(fixtures, string(sql))
	}
	db := openFilterDB(t)
	for _, fixture := range fixtures {
		db.exec(t, fixture)
	}
	db.exec(t, `UPDATE project_actor_roles SET role_level=55 WHERE actor_id IN ($1,$2);
		UPDATE project_members SET role_level=55 WHERE project_id=$3 AND actor_id IN ($1,$2);
		INSERT INTO triage_rehearsal_projects (project_id,enabled) VALUES ($3,true)`, firstActor, secondActor, pilotProject)
	db.issue(t, 831, firstActor, "Search queue reload shows a duplicate row", "Nightly search queue reload shows a duplicate row", "", "", "new", "public")
	db.issue(t, 832, secondActor, "Duplicate row on nightly search queue reload", "Nightly search queue reload shows a duplicate row", "", "", "resolved", "public")
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	catalogue := triagepostgres.NewCatalogue(db.pool, reader)
	return triageDecisionDB{db, reader, catalogue, triagepostgres.NewRunStore(db.pool),
		triagepostgres.NewDecisionStore(db.pool, catalogue, reader), workspaceFixtureID(831), workspaceFixtureID(832)}
}

func (db triageDecisionDB) proposal(t *testing.T, ctx context.Context, key string) triage.DecisionDraft {
	t.Helper()
	snapshot, err := db.catalogue.Read(ctx, firstActor, db.source)
	if err != nil || len(snapshot.Candidates) != 1 || snapshot.Candidates[0].Ref.ID != db.original {
		t.Fatalf("expected one authorized evidence item: %+v, %v", snapshot, err)
	}
	run, err := db.runs.Create(ctx, firstActor, key, snapshot.Source.Ref)
	if err != nil {
		t.Fatal(err)
	}
	lease, ok, err := db.runs.Claim(ctx)
	if err != nil || !ok || lease.ID != run.ID {
		t.Fatalf("claim = %+v, %t, %v", lease, ok, err)
	}
	outcome := triage.Outcome{Source: snapshot.Source.Ref, Original: &snapshot.Candidates[0].Ref, Reason: "similar_failure"}
	if ok, err := db.runs.Finish(ctx, lease, triage.RunProposal, outcome); !ok || err != nil {
		t.Fatalf("finish proposal = %t, %v", ok, err)
	}
	state, err := db.decisions.State(ctx, firstActor, run.ID)
	if err != nil || state.ActionID == "" || state.Choice != "" {
		t.Fatalf("proposal action = %+v, %v", state, err)
	}
	return triage.DecisionDraft{RunID: run.ID, ActionID: state.ActionID, Choice: triage.ApproveDuplicate}
}

func (db triageDecisionDB) counts(t *testing.T, ctx context.Context, edges, history, receipts int) {
	t.Helper()
	var actualEdges, actualHistory, actualReceipts int
	err := db.admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM issue_relationships),
		(SELECT count(*) FROM issue_rehearsal_relationship_history),
		(SELECT count(*) FROM triage_rehearsal_decisions)`).Scan(&actualEdges, &actualHistory, &actualReceipts)
	if err != nil || actualEdges != edges || actualHistory != history || actualReceipts != receipts {
		t.Fatalf("edges/history/decisions=(%d,%d,%d), want=(%d,%d,%d): %v", actualEdges, actualHistory, actualReceipts, edges, history, receipts, err)
	}
}

func TestTriageDecisionPostgresAtomicReceiptAndReplay(t *testing.T) {
	db := openTriageDecisionDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	draft := db.proposal(t, ctx, "rollback")
	var reviewedOriginalRevision string
	if err := db.admin.QueryRow(ctx, `SELECT original_revision FROM triage_rehearsal_runs WHERE id=$1`, draft.RunID).Scan(&reviewedOriginalRevision); err != nil {
		t.Fatal(err)
	}
	before := (triageRunDB{filterDB: db.filterDB}).issueSnapshot(t)
	db.exec(t, `ALTER TABLE triage_rehearsal_decisions ADD CONSTRAINT fixture_force_decision_error CHECK (false) NOT VALID`)
	if result, err := db.decisions.Decide(ctx, firstActor, draft); err == nil || result.RelationshipID != "" {
		t.Fatalf("failed receipt got a confirmed link: %+v, %v", result, err)
	}
	db.counts(t, ctx, 0, 0, 0)
	if got := (triageRunDB{filterDB: db.filterDB}).issueSnapshot(t); got != before {
		t.Fatal("decision failure changed Issue state")
	}
	db.exec(t, `ALTER TABLE triage_rehearsal_decisions DROP CONSTRAINT fixture_force_decision_error`)
	type result struct {
		state triage.DecisionState
		err   error
	}
	outputs := make(chan result, 2)
	for range 2 {
		go func() {
			state, err := db.decisions.Decide(ctx, firstActor, draft)
			outputs <- result{state, err}
		}()
	}
	first, retry := <-outputs, <-outputs
	if first.err != nil || retry.err != nil || first.state != retry.state || first.state.Choice != triage.ApproveDuplicate || first.state.RelationshipID == "" {
		t.Fatalf("concurrent approval and retry = %+v, %+v", first, retry)
	}
	db.counts(t, ctx, 1, 2, 1)
	var outwardKind int
	var historyActor string
	err := db.admin.QueryRow(ctx, `SELECT next_kind,actor_id FROM issue_rehearsal_relationship_history WHERE issue_id=$1`, db.source).
		Scan(&outwardKind, &historyActor)
	if err != nil || outwardKind != int(issues.RelationshipDuplicateOf) || historyActor != firstActor {
		t.Fatalf("ordinary source history = %d, %q, %v", outwardKind, historyActor, err)
	}
	if _, err := db.decisions.Decide(ctx, secondActor, draft); !errors.Is(err, triage.ErrUnavailable) {
		t.Fatalf("private decision returned %v", err)
	}
	db.exec(t, `UPDATE triage_rehearsal_projects SET enabled=false WHERE project_id=$1`, pilotProject)
	if receipt, err := db.decisions.Decide(ctx, firstActor, draft); err != nil || receipt != first.state {
		t.Fatalf("already-decided replay after disable = %+v, %v", receipt, err)
	}
	db.counts(t, ctx, 1, 2, 1)
	db.exec(t, `UPDATE triage_rehearsal_runs SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, draft.RunID)
	if _, ok, err := db.runs.Claim(ctx); err != nil || ok {
		t.Fatalf("decided expired run was claimable: %t, %v", ok, err)
	}
	var auditedRevision string
	var proposalScrubbed bool
	err = db.admin.QueryRow(ctx, `SELECT d.original_revision, r.original_revision IS NULL
		FROM triage_rehearsal_decisions d JOIN triage_rehearsal_runs r ON r.id=d.run_id WHERE d.run_id=$1`, draft.RunID).
		Scan(&auditedRevision, &proposalScrubbed)
	if err != nil || auditedRevision != reviewedOriginalRevision || !proposalScrubbed {
		t.Fatalf("expired receipt evidence = %q, scrubbed=%t, %v", auditedRevision, proposalScrubbed, err)
	}
	if receipt, err := db.decisions.Decide(ctx, firstActor, draft); err != nil || receipt != first.state {
		t.Fatalf("already-decided replay after expiry = %+v, %v", receipt, err)
	}
}

func TestTriageDecisionPostgresCompetingDecisionAndManualLink(t *testing.T) {
	t.Run("choose once", func(t *testing.T) {
		db := openTriageDecisionDB(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		draft := db.proposal(t, ctx, "choose")
		type result struct {
			choice triage.DecisionChoice
			err    error
		}
		results := make(chan result, 2)
		for _, choice := range []triage.DecisionChoice{triage.ApproveDuplicate, triage.DismissProposal} {
			go func() {
				candidate := draft
				candidate.Choice = choice
				_, err := db.decisions.Decide(ctx, firstActor, candidate)
				results <- result{choice, err}
			}()
		}
		first, second := <-results, <-results
		if first.err != nil {
			first, second = second, first
		}
		if first.err != nil || !errors.Is(second.err, triage.ErrDecisionConflict) {
			t.Fatalf("competing decisions = %+v, %+v", first, second)
		}
		if first.choice == triage.ApproveDuplicate {
			db.counts(t, ctx, 1, 2, 1)
		} else {
			db.counts(t, ctx, 0, 0, 1)
		}
	})
	t.Run("manual link first", func(t *testing.T) {
		db := openTriageDecisionDB(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		draft := db.proposal(t, ctx, "manual")
		_, err := db.reader.SaveRelationship(ctx, firstActor, issues.RelationshipDraft{IssueID: db.source, PeerIssueID: db.original, Kind: issues.RelationshipRelated})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.decisions.Decide(ctx, firstActor, draft); !errors.Is(err, triage.ErrStale) && !errors.Is(err, triage.ErrDecisionConflict) {
			t.Fatalf("older proposal replaced a manually added link: %v", err)
		}
		db.counts(t, ctx, 1, 2, 0)
	})
}

func TestTriageDecisionPostgresRevocationBeforeLockedAuthorization(t *testing.T) {
	db := openTriageDecisionDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	draft := db.proposal(t, ctx, "revoked")
	lock, err := db.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `SELECT id FROM issues WHERE id=$1 FOR UPDATE`, db.source); err != nil {
		t.Fatal(err)
	}
	observer, err := pgx.ConnectConfig(ctx, db.admin.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	result := make(chan error, 1)
	go func() { _, err := db.decisions.Decide(ctx, firstActor, draft); result <- err }()
	for {
		var waiting bool
		if err := observer.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1::integer=ANY(pg_blocking_pids(pid)))`,
			db.admin.PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("approval skipped selected issue lock: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
	}
	if _, err := lock.Exec(ctx, `UPDATE project_actor_roles SET role_level=25 WHERE actor_id=$1`, firstActor); err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(ctx, `UPDATE project_members SET role_level=25 WHERE actor_id=$1 AND project_id=$2`, firstActor, pilotProject); err != nil {
		t.Fatal(err)
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, triage.ErrStale) && !errors.Is(err, triage.ErrUnavailable) {
			t.Fatalf("revoked actor's approval returned %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	db.counts(t, ctx, 0, 0, 0)
}
