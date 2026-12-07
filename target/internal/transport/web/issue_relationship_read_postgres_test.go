package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

// Epic 944: the selected issue and each sibling must be independently authorized.
func TestIssueRelationshipInspectorReportsAuthorizedComplements(t *testing.T) {
	db := openFilterDB(t)
	seedCompatibilityGraph(t, db)
	db.exec(t, `UPDATE project_actor_roles SET role_level=40 WHERE actor_id=$1`, firstActor)
	db.exec(t, `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type)
		VALUES ($1,$2,2),($1,$3,1),($1,$4,1),($1,$5,1)`, workspaceFixtureID(701), workspaceFixtureID(702),
		workspaceFixtureID(705), workspaceFixtureID(704), workspaceFixtureID(706))
	db.exec(t, `INSERT INTO issue_relationship_activity (issue_id,sibling_id,actor_id,event_type,next_kind,created_at)
		VALUES ($1,$2,$3,'relationship_added',2,'2025-01-16'), ($1,$4,$3,'relationship_added',1,'2025-01-16')`,
		workspaceFixtureID(701), workspaceFixtureID(702), firstActor, workspaceFixtureID(704))
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	ctx := context.Background()
	assert := func(subject int, want map[string]int, wantActivity int) {
		t.Helper()
		tx, err := db.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		detail, err := reader.ReadDetails(ctx, tx, firstActor, pilotProject, workspaceFixtureID(subject))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reader.ReadDetails(ctx, tx, firstActor, publicProject, workspaceFixtureID(subject)); !errors.Is(err, issues.ErrIssueUnavailable) {
			t.Fatalf("selected project mismatch = %v", err)
		}
		if !detail.CanManageRelationships {
			t.Fatal("an updater of this issue lost ordinary relationship controls")
		}
		got := map[string]int{}
		for _, row := range detail.Relationships {
			if row.ReadOnly || row.ID == "" || row.Version < 1 || row.SiblingSummary != "Graph fixture" {
				t.Fatalf("active relationship projection has incorrect writable identity or visible label: %+v", row)
			}
			got[row.SiblingID] = row.Kind
		}
		if len(detail.Relationships) != len(want) || !reflect.DeepEqual(got, want) {
			t.Fatalf("relationship complement/scoping: got %+v, want %v", detail.Relationships, want)
		}
		var events int
		for _, event := range detail.History {
			if event.Type != "relationship_added" {
				continue
			}
			events++
			if event.Actor != "reporter" || event.OccurredAt == nil || event.NoteID != "" {
				t.Fatalf("unsafe or unattributed activity: %+v", event)
			}
		}
		if events != wantActivity {
			t.Fatalf("visible relationship history count = %d, want %d", events, wantActivity)
		}
	}
	assert(701, map[string]int{workspaceFixtureID(702): 2, workspaceFixtureID(705): 1}, 1)
	assert(702, map[string]int{workspaceFixtureID(701): 3}, 0)
	db.exec(t, `UPDATE issues SET visibility='private',reporter_id=$2 WHERE id=$1`, workspaceFixtureID(702), secondActor)
	assert(701, map[string]int{workspaceFixtureID(705): 1}, 0)
}

// TestCase 59497f38-4b45-4741-bb59-a14de62e4b0e.
func TestCompatibilityRelationshipQuarantineProjection(t *testing.T) {
	type importRow struct {
		source, target string
		kind           int
	}
	row := func(source, target, kind int) importRow {
		return importRow{workspaceFixtureID(source), workspaceFixtureID(target), kind}
	}
	// Physical order differs from semantic direction in the two clean pairs.
	imports := []importRow{
		row(701, 702, 1), row(701, 702, 2), row(701, 702, 99),
		row(701, 703, 0), row(701, 703, 1), row(702, 701, 1),
		row(704, 703, 0), row(704, 703, 1),
		row(706, 705, 3), row(707, 708, 3), row(708, 707, 2),
	}
	const hiddenSummary = "Sealed private sibling"
	store := openReportingDBWithMigrationSetup(t, func(db *reportingDB, migration string) {
		if migration != "0017_issue_relationship_lifecycle.sql" {
			return
		}
		db.exec(t, `INSERT INTO projects(id,name,enabled,is_public,initial_status,initial_resolution,initial_visibility)
			VALUES ($1,'Upgrade project',true,true,'new','open','public');
			INSERT INTO project_actor_roles(actor_id,role_level) VALUES ($2,40),($3,25);
			INSERT INTO project_categories(id,project_id,name,enabled) VALUES ($4,$1,'Control',true)`, pilotProject, firstActor, secondActor, pilotCategory)
		for _, id := range []int{701, 702, 703, 704, 705, 706, 707, 708} {
			reporter, visibility, summary := firstActor, "public", "Upgrade issue"
			if id == 703 {
				reporter, visibility, summary = secondActor, "private", hiddenSummary
			}
			db.exec(t, `INSERT INTO issues(id,project_id,category_id,reporter_id,summary,description,steps,additional_information,status,resolution,visibility,legacy_issue_id)
				VALUES ($1,$2,$3,$4,$5,'','','','new','open',$6,$7)`, workspaceFixtureID(id), pilotProject,
				pilotCategory, reporter, summary, visibility, id)
		}
		for _, raw := range imports {
			db.exec(t, `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type)
				VALUES ($1,$2,$3)`, raw.source, raw.target, raw.kind)
		}
	})
	assertImports := func() {
		t.Helper()
		rows, err := store.admin.Query(t.Context(), `SELECT source_issue_id::text,target_issue_id::text,relationship_type
			FROM issue_relationship_import_rows ORDER BY source_issue_id,target_issue_id,relationship_type`)
		if err != nil {
			t.Fatal(err)
		}
		exact, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (importRow, error) {
			var raw importRow
			err := row.Scan(&raw.source, &raw.target, &raw.kind)
			return raw, err
		})
		if err != nil || !reflect.DeepEqual(exact, imports) {
			t.Fatalf("raw upgrade data = %+v, want %+v (%v)", exact, imports, err)
		}

		rows, err = store.admin.Query(t.Context(), `SELECT source_issue_id::text||'/'||target_issue_id::text
			FROM issue_relationship_quarantine ORDER BY source_issue_id,target_issue_id`)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		want := []string{
			workspaceFixtureID(701) + "/" + workspaceFixtureID(702),
			workspaceFixtureID(701) + "/" + workspaceFixtureID(703),
			workspaceFixtureID(703) + "/" + workspaceFixtureID(704),
		}
		if err != nil || !reflect.DeepEqual(held, want) {
			t.Fatalf("quarantined pairs = %v, want %v (%v)", held, want, err)
		}
		var active int
		if err := store.admin.QueryRow(t.Context(), "SELECT count(*) FROM issue_relationships").Scan(&active); err != nil || active != 2 {
			t.Fatalf("expected only the two unambiguous active pairs, got %d (%v)", active, err)
		}
	}
	assertImports()
	for _, privateRead := range []string{
		"SELECT source_issue_id FROM issue_relationship_import_rows",
		"SELECT source_issue_id FROM issue_relationship_quarantine",
	} {
		_, err := store.pool.Exec(t.Context(), privateRead)
		var denied *pgconn.PgError
		if !errors.As(err, &denied) || denied.Code != "42501" {
			t.Fatalf("private import diagnostic read = %v", err)
		}
	}
	server, session, other := verifyProjectSessions(t)
	projectReader := projectpostgres.New(store.pool)
	server.AttachProjects(projectReader)
	reader := issuepostgres.NewIssueReader(store.pool, projectReader, app.IssueProfiles{Identity: server.sessions})
	access := app.QueueAccess(projectReader, reader)
	config, provider := app.PilotCompatibility(20, false)
	queue := reportingpostgres.NewQueue(store.pool, access, provider)
	server.AttachQueue(queue)
	filters := reportingpostgres.FilterStore{Pool: store.pool, AuthorizeProject: access.Project}
	if err := server.AttachCompatibilityFilters(config, filters, queue); err != nil {
		t.Fatal(err)
	}
	db := filterDB{queueDB: queueDB{store, server, access, session, other}, config: config, store: filters, scope: "project=" + pilotProject}
	for _, test := range []struct {
		kind, endpoint int
		want           []int
	}{
		{1, 702, []int{701}},
		{2, 702, []int{701}},
		{3, 701, []int{702}},
		{2, 706, []int{705}},
		{3, 705, []int{706}},
		{2, 707, []int{708}},
		{3, 708, []int{707}},
		{-1, -2, []int{704}},
		{-2, 702, []int{704, 705, 706, 707, 708}},
		{-1, 703, nil},
	} {
		values := url.Values{"relationship_type": {strconv.Itoa(test.kind)}, "relationship_bug": {strconv.Itoa(test.endpoint)}}
		db.results(t, db.search(t, db.session, "", "&"+values.Encode()), db.session, test.want...)
	}
	for _, view := range []struct {
		subject, sibling int
		kinds            []int
	}{{701, 702, []int{1, 2}}, {702, 701, []int{1, 3}}, {704, 0, nil}} {
		detail, err := reader.ReadIssue(t.Context(), firstActor, workspaceFixtureID(view.subject))
		if err != nil || !detail.CanManageRelationships {
			t.Fatalf("writable issue %d was unavailable: %v", view.subject, err)
		}
		var visible []int
		for _, relation := range detail.Relationships {
			if !relation.ReadOnly || relation.ID != "" || relation.Version != 0 ||
				relation.SiblingID != workspaceFixtureID(view.sibling) || relation.SiblingSummary != "Upgrade issue" {
				t.Fatalf("quarantine escaped its authorized read-only projection: %+v", relation)
			}
			visible = append(visible, relation.Kind)
		}
		if !reflect.DeepEqual(visible, view.kinds) {
			t.Fatalf("issue %d quarantined meanings = %v, want %v", view.subject, visible, view.kinds)
		}
		path := workspacePath + "?" + db.scope + "&issue=" + workspaceFixtureID(view.subject)
		res := visit(server, http.MethodGet, path, "", session, nil)
		if body := res.Body.String(); res.Code != http.StatusOK ||
			strings.Contains(body, hiddenSummary) || strings.Contains(body, workspaceFixtureID(703)) {
			t.Fatalf("issue %d Inspector exposed a hidden endpoint or returned %d", view.subject, res.Code)
		}
	}
	assertMixedUpgradeRelationshipWrites(t, db, reader)
	assertImports()
}

func assertMixedUpgradeRelationshipWrites(t *testing.T, db filterDB, reader *issuepostgres.IssueReader) {
	t.Helper()
	db.exec(t, "GRANT INSERT (source_issue_id,target_issue_id,relationship_type), UPDATE (relationship_type,version), DELETE ON issue_relationships TO "+db.role)
	db.exec(t, "GRANT UPDATE (updated_at) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION issue_relationship_pair_quarantined(uuid,uuid) TO "+db.role)
	db.exec(t, "GRANT INSERT ON issue_relationship_activity TO "+db.role)
	if err := db.server.AttachIssueRelationships(reader); err != nil {
		t.Fatal(err)
	}
	send := issueLifecycleHTTPS(t, db.server)
	post := func(from, to int, kind int, want int, failure string) {
		t.Helper()
		path := issueRelationshipPath(workspaceFixtureID(from))
		token := db.server.issueRelationships.sign(firstActor, db.session, "put", path, "")
		origin := http.Header{
			"Origin": {testOrigin}, "Content-Type": {"application/json"}, relationshipProofHeader: {token},
		}
		code, _, body := send(http.MethodPost, path, db.session, fmt.Sprintf(`{"sibling_id":%q,"kind":%d}`, workspaceFixtureID(to), kind), origin)
		var expected string
		if failure != "" {
			expected = fmt.Sprintf("{\"error\":%q}\n", failure)
		}
		if code != want || body != expected {
			t.Fatalf("issue %d relationship with %d returned %d %q, want %d %q", from, to, code, body, want, expected)
		}
	}
	snapshot := func() string {
		t.Helper()
		var state string
		if err := db.admin.QueryRow(t.Context(), `SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(i) ORDER BY i.id) FROM issues i),
			(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id) FROM issue_relationships r),
			(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM issue_relationship_activity a))::text`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	edge := func(from, to, kind int, revision int64) string {
		t.Helper()
		var id string
		var currentKind int
		var currentRevision int64
		err := db.admin.QueryRow(t.Context(), `SELECT id::text,relationship_type,version
			FROM issue_relationships WHERE source_issue_id=$1 AND target_issue_id=$2`,
			workspaceFixtureID(from), workspaceFixtureID(to)).Scan(&id, &currentKind, &currentRevision)
		if err != nil || id == "" || currentKind != kind || currentRevision != revision {
			t.Fatalf("stored clean pair %d/%d: id=%q kind=%d revision=%d (%v)", from, to, id, currentKind, currentRevision, err)
		}
		return id
	}

	firstEdge := edge(705, 706, issues.RelationshipParentOf, 1)
	edge(707, 708, issues.RelationshipChildOf, 1)
	initial := snapshot()
	post(701, 702, issues.RelationshipRelated, http.StatusForbidden, "relationship_forbidden")
	post(702, 701, issues.RelationshipChildOf, http.StatusForbidden, "relationship_forbidden")
	post(704, 703, issues.RelationshipRelated, http.StatusNotFound, "relationship_unavailable")
	if snapshot() != initial {
		t.Fatal("relationship refusal changed issue, edge, or activity rows")
	}
	post(706, 705, issues.RelationshipChildOf, http.StatusNoContent, "")
	if snapshot() != initial {
		t.Fatal("equivalent reverse request changed the migrated edge or wrote activity")
	}
	post(706, 705, issues.RelationshipRelated, http.StatusNoContent, "")
	if current := edge(705, 706, issues.RelationshipRelated, 2); current != firstEdge {
		t.Fatalf("replacement changed canonical identity from %s to %s", firstEdge, current)
	}
	var attributed, total int
	err := db.admin.QueryRow(t.Context(), `SELECT count(*),(SELECT count(*) FROM issue_relationship_activity)
		FROM issue_relationship_activity a JOIN issues i ON i.id=a.issue_id AND i.updated_at=a.created_at
		WHERE a.actor_id=$1 AND a.event_type='relationship_changed' AND a.next_kind=1
		AND ((a.issue_id=$2 AND a.sibling_id=$3 AND a.prior_kind=2)
		  OR (a.issue_id=$3 AND a.sibling_id=$2 AND a.prior_kind=3))`,
		firstActor, workspaceFixtureID(705), workspaceFixtureID(706)).Scan(&attributed, &total)
	if err != nil || total != 2 || attributed != 2 {
		t.Fatalf("replacement endpoint attribution and timestamps: matching=%d total=%d err=%v", attributed, total, err)
	}

	db.exec(t, `CREATE FUNCTION refuse_second_mixed_relationship_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.issue_id > NEW.sibling_id AND EXISTS (SELECT 1 FROM issue_relationship_activity
				WHERE issue_id=NEW.sibling_id AND sibling_id=NEW.issue_id AND created_at=NEW.created_at) THEN
				RAISE EXCEPTION 'fixture second mixed relationship audit';
			END IF;
			RETURN NEW;
		END; $$;
		CREATE TRIGGER refuse_second_mixed_relationship_audit BEFORE INSERT ON issue_relationship_activity
		FOR EACH ROW EXECUTE FUNCTION refuse_second_mixed_relationship_audit()`)
	beforeFault := snapshot()
	err = reader.PutIssueRelationship(t.Context(), firstActor, workspaceFixtureID(706), workspaceFixtureID(705), issues.RelationshipParentOf)
	var fault *pgconn.PgError
	if !errors.As(err, &fault) || fault.Message != "fixture second mixed relationship audit" {
		t.Fatalf("second endpoint audit fault did not occur after the first insertion: %v", err)
	}
	if snapshot() != beforeFault {
		t.Fatal("second endpoint audit fault changed the edge, endpoints, or activity")
	}
}
