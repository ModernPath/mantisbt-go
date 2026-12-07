package web

import (
	"net/url"
	"strconv"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

func seedCompatibilityGraph(t *testing.T, db filterDB) {
	t.Helper()
	for _, id := range []int{701, 702, 703, 705, 706} {
		db.issue(t, id, firstActor, "Graph fixture", "", "", "", "new", "public")
	}
	db.issue(t, 704, secondActor, "Hidden fixture", "", "", "", "new", "private")
	db.exec(t, `UPDATE issues SET project_id=$1, category_id=$2 WHERE id=$3;
		UPDATE issues SET project_id=$4 WHERE id=$5`,
		publicProject, foreignCategory, workspaceFixtureID(705), otherPrivate, workspaceFixtureID(706))
}

// SR-329-0: tags keep independent required, optional and excluded groups.
// The pinned fixture resolves names before applying policy and appends the
// numeric selector after resolving the optional name group.
func TestCompatibilityTagGroupsAndPolicy(t *testing.T) {
	db := openFilterDB(t)
	seedCompatibilityGraph(t, db)
	config, provider := app.PilotCompatibility(20, false)
	provider.TagDelimiter = ";"
	queue := reportingpostgres.NewQueue(db.pool, db.access, provider)
	db.server.AttachQueue(queue)
	if err := db.server.AttachCompatibilityFilters(config, db.store, queue); err != nil {
		t.Fatal(err)
	}
	db.exec(t, `INSERT INTO issue_tags VALUES (94121,'fixture-red'),(94122,'fixture-blue'),
		(94123,'fixture-blocked'),(94124,'fixture-green');
		INSERT INTO issue_tag_links VALUES ($1,94121),($2,94122),($3,94121),($3,94122),
		($3,94123),($4,94121),($5,94124),($6,94121)`,
		workspaceFixtureID(701), workspaceFixtureID(702), workspaceFixtureID(703),
		workspaceFixtureID(704), workspaceFixtureID(705), workspaceFixtureID(706))

	db.scope = ""
	full := []int{701, 702, 703, 705}
	for _, test := range []struct {
		name, text string
		id         string
		want       []int
	}{
		{"required with excluded", "+fixture-red; fixture-blue; -fixture-blocked", "0", []int{701}},
		{"options", "fixture-blue;fixture-green", "0", []int{702, 703, 705}},
		{"only exclusion", "-fixture-blocked", "0", []int{701, 702, 705}},
		{"required and selected", "+fixture-red", "94124", nil},
		{"optional and selected", "fixture-blue", "94124", []int{702, 703, 705}},
		{"wrong separator", "fixture-blue,fixture-green", "0", full},
		{"unknown required", "+fixture-missing", "0", full},
		{"unknown beside a known optional", "fixture-blue;+fixture-missing", "999991", []int{702, 703}},
	} {
		t.Run(test.name, func(t *testing.T) {
			values := url.Values{"tag_string": {test.text}, "tag_select": {test.id}}
			db.results(t, db.search(t, db.session, "", "&"+values.Encode()), db.session, test.want...)
		})
	}
	db.exec(t, `UPDATE issues SET severity=75 WHERE legacy_issue_id=701`)
	db.results(t, db.search(t, db.session, "", "&match_type=1&severity%5B%5D=75&tag_string=missing"), db.session, 701)
	db.exec(t, `INSERT INTO workspace_filter_policies (scope,tag_threshold) VALUES ($1,55)`, publicProject)
	db.results(t, db.search(t, db.session, "", "&tag_string=fixture-green"), db.session)
	db.results(t, db.search(t, db.session, "", "&tag_string=-fixture-green"), db.session, full...)
	db.exec(t, `INSERT INTO workspace_filter_policies (scope,tag_threshold) VALUES ($1,55),($2,55)`, pilotProject, zeroProject)
	db.results(t, db.search(t, db.session, "", "&tag_string=fixture-blue"), db.session, full...)
	db.scope = "project=" + publicProject
	db.results(t, db.search(t, db.session, "", "&tag_string=fixture-blue"), db.session, 705)
}

// SR-329-0: preserve relationship direction while refusing to infer edges to
// endpoints outside the already-authorized issue set.
func TestCompatibilityRelationshipDirectionsAndHiddenEndpoints(t *testing.T) {
	db := openFilterDB(t)
	seedCompatibilityGraph(t, db)
	db.exec(t, `INSERT INTO issue_relationships VALUES ($1,$2,2),($1,$3,1),($2,$5,2),($4,$1,1)`,
		workspaceFixtureID(701), workspaceFixtureID(702), workspaceFixtureID(704),
		workspaceFixtureID(705), workspaceFixtureID(706))
	db.scope = ""
	for _, test := range []struct {
		name           string
		kind, endpoint int
		want           []int
	}{
		{"all", -1, 0, []int{701, 702, 703, 705}},
		{"direction", 2, 702, []int{701}},
		{"reverse", 3, 702, nil},
		{"complement", 3, 701, []int{702}},
		{"symmetric", 1, 701, []int{705}},
		{"no edge", -1, -2, []int{703}},
		{"unlinked to one visible issue", -2, 701, []int{703}},
		{"missing endpoint", -1, 709999, nil},
		{"private endpoint", -1, 704, nil},
		{"unavailable project endpoint", -1, 706, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			values := url.Values{
				"relationship_type": {strconv.Itoa(test.kind)},
				"relationship_bug":  {strconv.Itoa(test.endpoint)},
			}
			db.results(t, db.search(t, db.session, "", "&"+values.Encode()), db.session, test.want...)
		})
	}
}

// SR-329-0: own, foreign and unset actor selectors use only facts the current
// role is allowed to see, including private notes and monitored issues.
func TestCompatibilityPeopleSelectorsWithRoleChange(t *testing.T) {
	db := openFilterDB(t)
	seedCompatibilityGraph(t, db)
	db.issue(t, 707, secondActor, "Unassigned issue", "", "", "", "new", "public")
	db.exec(t, `INSERT INTO legacy_actor_aliases VALUES (1,$1),(2,$2);
		UPDATE issues SET reporter_id=$1 WHERE legacy_issue_id IN (702,705,706);
		UPDATE issues SET project_id=$3, category_id=$4 WHERE legacy_issue_id=707;
		UPDATE issues SET assignee_id=$1 WHERE legacy_issue_id IN (702,705);
		UPDATE issues SET assignee_id=$2 WHERE legacy_issue_id IN (701,704,706);
		INSERT INTO workspace_filter_policies(scope,handler_threshold,monitor_threshold)
			VALUES ($5,55,55);
		INSERT INTO issue_monitors VALUES ($6,$2),($7,$1),($8,$1);
		INSERT INTO issue_notes(issue_id,legacy_note_id,author_id,note,visibility)
			VALUES ($6,7911,$2,'Own private note','private'),
			       ($7,7912,$1,'Foreign private note','private'),
			       ($8,7913,$1,'Foreign public note','public'),
			       ($9,7914,$2,'Own note on hidden issue','public')`,
		secondActor, firstActor, publicProject, foreignCategory, pilotProject,
		workspaceFixtureID(701), workspaceFixtureID(702), workspaceFixtureID(703), workspaceFixtureID(704))
	db.scope = ""
	selectPeople := func(field string, values ...string) string {
		t.Helper()
		params := url.Values{field + "[]": values}
		return db.search(t, db.session, "", "&"+params.Encode())
	}

	db.results(t, selectPeople("reporter_id", "-1"), db.session, 701, 703)
	db.results(t, selectPeople("reporter_id", "1"), db.session, 702, 705, 707)
	db.results(t, selectPeople("reporter_id", "-2"), db.session)
	db.results(t, selectPeople("handler_id", "-1"), db.session, 701)
	db.results(t, selectPeople("handler_id", "1"), db.session, 705)
	db.results(t, selectPeople("handler_id", "-1", "1", "-2"), db.session, 701, 705, 707)
	db.results(t, selectPeople("note_user_id", "-1"), db.session, 701)
	foreignNotes := selectPeople("note_user_id", "1")
	db.results(t, foreignNotes, db.session, 703)
	db.results(t, selectPeople("note_user_id", "-2"), db.session, 702, 705, 707)
	db.results(t, selectPeople("monitor_user_id", "-1"), db.session, 701)
	foreignMonitors := selectPeople("monitor_user_id", "1")
	db.results(t, foreignMonitors, db.session)
	db.results(t, selectPeople("monitor_user_id", "-2"), db.session, 702, 703, 705, 707)

	db.exec(t, `UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2`,
		pilotProject, firstActor)
	db.results(t, selectPeople("handler_id", "1"), db.session, 702, 705)
	db.results(t, selectPeople("handler_id", "-2"), db.session, 703, 707)
	db.results(t, foreignNotes, db.session, 702, 703)
	db.results(t, foreignMonitors, db.session, 702, 703)
	db.results(t, selectPeople("monitor_user_id", "-2"), db.session, 705, 707)

	db.exec(t, `UPDATE project_members SET role_level=NULL WHERE project_id=$1 AND actor_id=$2`,
		pilotProject, firstActor)
	db.results(t, foreignNotes, db.session, 703)
	db.results(t, foreignMonitors, db.session)
}
