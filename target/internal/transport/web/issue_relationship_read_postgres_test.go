package web

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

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

// Epic 944 L3: both positive and negative legacy filters keep authorized
// meanings over quarantined imports without offering a writable edge identity.
func TestCompatibilityRelationshipQuarantineProjection(t *testing.T) {
	store := openReportingDBWithMigrationSetup(t, func(db *reportingDB, migration string) {
		if migration != "0017_issue_relationship_lifecycle.sql" {
			return
		}
		db.exec(t, `INSERT INTO projects(id,name,enabled,is_public,initial_status,initial_resolution,initial_visibility)
			VALUES ($1,'Upgrade project',true,true,'new','open','public');
			INSERT INTO project_actor_roles(actor_id,role_level) VALUES ($2,40),($3,25);
			INSERT INTO project_categories(id,project_id,name,enabled) VALUES ($4,$1,'Control',true)`, pilotProject, firstActor, secondActor, pilotCategory)
		for _, id := range []int{701, 702, 703, 704, 705, 706} {
			reporter, visibility := firstActor, "public"
			if id == 703 {
				reporter, visibility = secondActor, "private"
			}
			db.exec(t, `INSERT INTO issues(id,project_id,category_id,reporter_id,summary,description,steps,additional_information,status,resolution,visibility,legacy_issue_id)
				VALUES ($1,$2,$3,$4,'Upgrade issue','','','','new','open',$5,$6)`, workspaceFixtureID(id), pilotProject,
				pilotCategory, reporter, visibility, id)
		}
		db.exec(t, `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type)
			VALUES ($1,$2,1),($2,$1,1),($1,$2,2),($1,$3,0),($1,$3,1),($4,$3,0),($4,$3,1),($6,$5,3)`,
			workspaceFixtureID(701), workspaceFixtureID(702), workspaceFixtureID(703), workspaceFixtureID(704),
			workspaceFixtureID(705), workspaceFixtureID(706))
	})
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
		{-1, -2, []int{704}},
		{-2, 702, []int{704, 705, 706}},
		{-1, 703, nil},
	} {
		values := url.Values{"relationship_type": {strconv.Itoa(test.kind)}, "relationship_bug": {strconv.Itoa(test.endpoint)}}
		db.results(t, db.search(t, db.session, "", "&"+values.Encode()), db.session, test.want...)
	}
	detail, err := reader.ReadIssue(context.Background(), firstActor, workspaceFixtureID(701))
	if err != nil {
		t.Fatal(err)
	}
	var visible []int
	for _, relation := range detail.Relationships {
		if !relation.ReadOnly || relation.ID != "" || relation.Version != 0 || relation.SiblingID != workspaceFixtureID(702) {
			t.Fatalf("quarantine escaped its authorized read-only projection: %+v", relation)
		}
		visible = append(visible, relation.Kind)
	}
	if !reflect.DeepEqual(visible, []int{1, 2}) {
		t.Fatalf("quarantined meanings = %v, want related and outgoing dependency", visible)
	}
}
