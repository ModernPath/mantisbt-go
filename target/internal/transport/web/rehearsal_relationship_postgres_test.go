package web

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func relationshipFixtureSQL(t *testing.T) string {
	t.Helper()
	path := os.Getenv("MANTIS_RELATIONSHIP_FIXTURE_SQL")
	if path == "" {
		t.Skip("set MANTIS_RELATIONSHIP_FIXTURE_SQL to the showcase relationship fixture")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}

func TestRehearsalRelationshipPostgresFixture(t *testing.T) {
	fixture := relationshipFixtureSQL(t)
	db := openFilterDB(t)
	db.issue(t, 751, firstActor, "Source", "", "", "", "new", "public")
	db.issue(t, 752, firstActor, "Peer", "", "", "", "new", "public")
	source, peer := workspaceFixtureID(751), workspaceFixtureID(752)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db.exec(t, `INSERT INTO issue_relationships VALUES ($2,$1,3),($1,$2,2)`, source, peer)
	_, err := db.admin.Exec(ctx, fixture)
	if err == nil || !strings.Contains(err.Error(), "needs reconciliation") {
		t.Fatalf("fixture duplicate preflight = %v", err)
	}
	var rows int
	var changed bool
	err = db.admin.QueryRow(ctx, `SELECT count(*), EXISTS (
		SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema()
		AND table_name='issue_relationships' AND column_name='relationship_id') FROM issue_relationships`).Scan(&rows, &changed)
	if err != nil || rows != 2 || changed {
		t.Fatalf("failed fixture changed legacy data or schema: rows=%d changed=%v err=%v", rows, changed, err)
	}
	db.exec(t, `DELETE FROM issue_relationships WHERE source_issue_id=$1`, source)
	db.exec(t, fixture)
	var storedSource, storedPeer string
	var kind int
	var identity string
	var version int64
	err = db.admin.QueryRow(ctx, `SELECT source_issue_id::text,target_issue_id::text,relationship_type,
		relationship_id::text,relationship_version FROM issue_relationships`).Scan(&storedSource, &storedPeer, &kind, &identity, &version)
	if err != nil || storedSource != source || storedPeer != peer || kind != 2 || !issues.ValidID(identity) || version != 1 {
		t.Fatalf("fixture changed relationship direction or identity: %s %s type=%d id=%s version=%d err=%v",
			storedSource, storedPeer, kind, identity, version, err)
	}
	for _, stmt := range []struct{ sql, state string }{
		{`INSERT INTO issue_relationships (source_issue_id,target_issue_id,relationship_type) VALUES ($1,$2,4)`, "23505"},
		{`UPDATE issue_relationships SET relationship_type=5 WHERE source_issue_id=$1 AND target_issue_id=$2`, "23514"},
		{`UPDATE issue_relationships SET relationship_id=gen_random_uuid() WHERE source_issue_id=$1 AND target_issue_id=$2`, "42501"},
		{`UPDATE issues SET summary='unauthorized fixture edit' WHERE id IN ($1,$2)`, "42501"},
	} {
		_, err := db.pool.Exec(ctx, stmt.sql, source, peer)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != stmt.state {
			t.Fatalf("fixture statement %s returned %v, want SQLSTATE %s", stmt.sql, err, stmt.state)
		}
	}
}

func TestRehearsalRelationshipPostgresConcurrentReverseAndRollback(t *testing.T) {
	fixture := relationshipFixtureSQL(t)
	db := openFilterDB(t)
	db.exec(t, fixture)
	db.exec(t, `UPDATE project_actor_roles SET role_level=70 WHERE actor_id=$1`, firstActor)
	db.issue(t, 753, firstActor, "Source", "", "", "", "new", "public")
	db.issue(t, 754, firstActor, "Peer", "", "", "", "new", "public")
	source, peer := workspaceFixtureID(753), workspaceFixtureID(754)
	store := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	lock, err := db.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `SELECT id FROM issues WHERE id=$1 FOR UPDATE`, source); err != nil {
		t.Fatal(err)
	}
	observer, err := pgx.ConnectConfig(ctx, db.admin.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())

	start := make(chan struct{})
	var ready sync.WaitGroup
	ready.Add(2)
	type saveResult struct {
		view issues.RelationshipView
		err  error
	}
	results := make(chan saveResult, 2)
	for _, draft := range []issues.RelationshipDraft{
		{IssueID: source, PeerIssueID: peer, Kind: issues.RelationshipParentOf},
		{IssueID: peer, PeerIssueID: source, Kind: issues.RelationshipChildOf},
	} {
		go func(draft issues.RelationshipDraft) {
			ready.Done()
			<-start
			view, err := store.SaveRelationship(ctx, firstActor, draft)
			results <- saveResult{view, err}
		}(draft)
	}
	ready.Wait()
	close(start)
	wait := time.NewTicker(10 * time.Millisecond)
	defer wait.Stop()
	for {
		var blocked int
		err := observer.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE application_name=$1 AND wait_event_type='Lock'`, db.schema).Scan(&blocked)
		if err != nil {
			t.Fatalf("waiting for both relationship writes to contend on the issue lock: %v", err)
		}
		if blocked == 2 {
			break
		}
		select {
		case early := <-results:
			t.Fatalf("relationship request finished before releasing the held issue lock: %+v", early)
		case <-wait.C:
		case <-ctx.Done():
			t.Fatal("both relationship requests did not reach the held issue lock")
		}
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || !issues.ValidID(first.view.ID) || first.view.ID != second.view.ID ||
		first.view.Version != 1 || second.view.Version != 1 || first.view.Kind == second.view.Kind {
		t.Fatalf("reverse concurrent saves = %+v, %+v", first, second)
	}
	var edges, history, touched int
	err = db.admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM issue_relationships WHERE relationship_id=$1),
		(SELECT count(*) FROM issue_rehearsal_relationship_history
		 WHERE relationship_id=$1 AND actor_id=$2 AND action='add' AND previous_kind IS NULL
		 AND ((issue_id=$3 AND peer_issue_id=$4 AND next_kind=2) OR (issue_id=$4 AND peer_issue_id=$3 AND next_kind=3))),
		(SELECT count(*) FROM issues WHERE id IN ($3,$4) AND updated_at > created_at)`, first.view.ID, firstActor, source, peer).Scan(&edges, &history, &touched)
	if err != nil || edges != 1 || history != 2 || touched != 2 {
		t.Fatalf("concurrent reverse state = edges:%d audited:%d touched:%d err:%v", edges, history, touched, err)
	}

	snapshot := func() string {
		t.Helper()
		var state string
		err := db.admin.QueryRow(ctx, `SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(edge) ORDER BY relationship_id) FROM issue_relationships edge),
			(SELECT jsonb_agg(to_jsonb(event) ORDER BY id) FROM issue_rehearsal_relationship_history event),
			(SELECT jsonb_agg(jsonb_build_array(i.id,i.updated_at) ORDER BY i.id) FROM issues i)
		)::text`).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := snapshot()
	db.exec(t, `CREATE FUNCTION refuse_second_relationship_history() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
		BEGIN
			IF EXISTS (SELECT 1 FROM issue_rehearsal_relationship_history WHERE relationship_id=NEW.relationship_id AND action='replace') THEN
				RAISE EXCEPTION 'fixture refused the second replacement history row';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER refuse_second_relationship_history BEFORE INSERT ON issue_rehearsal_relationship_history
		FOR EACH ROW EXECUTE FUNCTION refuse_second_relationship_history();`)
	draft := issues.RelationshipDraft{IssueID: peer, PeerIssueID: source, Kind: issues.RelationshipRelated}
	_, err = store.SaveRelationship(ctx, firstActor, draft)
	if err == nil || !strings.Contains(err.Error(), "second replacement history row") || snapshot() != before {
		t.Fatalf("second history failure did not preserve edge, history and issue timestamps: %v", err)
	}
	db.exec(t, `DROP TRIGGER refuse_second_relationship_history ON issue_rehearsal_relationship_history`)
	replaced, err := store.SaveRelationship(ctx, firstActor, draft)
	if err != nil || replaced.ID != first.view.ID || replaced.Version != 2 || replaced.Kind != issues.RelationshipRelated {
		t.Fatalf("retry after rollback = %+v, %v", replaced, err)
	}
	current := snapshot()
	_, err = store.RemoveRelationship(ctx, firstActor, issues.RelationshipRemovalDraft{IssueID: source, RelationshipID: replaced.ID, Version: 1})
	if !errors.Is(err, issues.ErrRelationshipStale) || snapshot() != current {
		t.Fatalf("stale removal changed edge, history or issue timestamps: %v", err)
	}
	_, err = store.RemoveRelationship(ctx, firstActor, issues.RelationshipRemovalDraft{IssueID: peer, RelationshipID: replaced.ID, Version: 2})
	if err != nil {
		t.Fatal(err)
	}
	var issueCount int
	err = db.admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM issue_relationships),
		(SELECT count(*) FROM issue_rehearsal_relationship_history WHERE relationship_id=$1 AND actor_id=$2 AND action='remove'
		 AND previous_kind=1 AND next_kind IS NULL), (SELECT count(*) FROM issues WHERE id IN ($3,$4))`,
		replaced.ID, firstActor, source, peer).Scan(&edges, &history, &issueCount)
	if err != nil || edges != 0 || history != 2 || issueCount != 2 {
		t.Fatalf("removal state = edges:%d audited:%d surviving parents:%d err:%v", edges, history, issueCount, err)
	}
}
