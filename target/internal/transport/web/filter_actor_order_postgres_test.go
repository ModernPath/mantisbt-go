package web

import (
	"fmt"
	"net/http"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
)

func TestCompatibilityPostgresActorSortUsesAuthorizedNames(t *testing.T) {
	t.Run("username", func(t *testing.T) { checkPostgresActorSort(t, false) })
	t.Run("configured_name", func(t *testing.T) { checkPostgresActorSort(t, true) })
}

func checkPostgresActorSort(t *testing.T, showRealName bool) {
	t.Helper()
	labels := app.PilotActorSortLabels([]identity.Account{
		{ID: firstActor, Username: "reporter", DisplayName: "adam"},
		{ID: secondActor, Username: "observer", DisplayName: "zara"},
	}, showRealName)
	db := openConfiguredFilterDBWithActorSort(t, 2, false, labels)
	for _, row := range []struct {
		id    int
		actor string
	}{
		{701, firstActor}, {702, secondActor}, {703, "retired-early-id"},
		{704, "retired-late-id"}, {705, firstActor},
	} {
		db.issue(t, row.id, row.actor, fmt.Sprintf("Actor sort issue %d", row.id), "", "", "", "new", "public")
	}
	db.exec(t, `INSERT INTO legacy_actor_aliases (legacy_actor_id,actor_id) VALUES
		(2,'retired-early-id'),(10,'retired-late-id');
		INSERT INTO workspace_filter_policies (scope,handler_threshold) VALUES ($1,55);
		UPDATE project_actor_roles SET role_level=55 WHERE actor_id=$2;
		UPDATE issues SET assignee_id=reporter_id WHERE legacy_issue_id<>705`, pilotProject, firstActor)

	check := func(location string, ids ...int) {
		t.Helper()
		for i := 0; i < len(ids); i += 2 {
			db.results(t, fmt.Sprintf("%s&page=%d", location, i/2+1), db.session, ids[i:min(i+2, len(ids))]...)
		}
	}
	search := func(field, direction string) string {
		t.Helper()
		response := visit(db.server, http.MethodGet, searchFilterPath+"?"+db.scope+"&sort="+field+"&dir="+direction,
			"", db.session, filterNavigation)
		if response.Code != http.StatusSeeOther || response.Header().Get("Location") == "" {
			t.Fatalf("actor sort allocation returned HTTP %d: %s", response.Code, response.Body.String())
		}
		return response.Header().Get("Location")
	}

	// The known usernames observer/reporter sort opposite their opaque actor IDs.
	// The deleted-user label user10 sorts before user2. Equal labels tie by issue ID.
	handlers := search("handler_id", "ASC")
	if showRealName {
		check(search("reporter_id", "ASC"), 705, 701, 704, 703, 702)
		check(search("reporter_id", "DESC"), 702, 703, 704, 705, 701)
		check(handlers, 701, 704, 703, 702, 705)
		check(search("handler_id", "DESC"), 702, 703, 704, 701, 705)
	} else {
		check(search("reporter_id", "ASC"), 702, 705, 701, 704, 703)
		check(search("reporter_id", "DESC"), 703, 704, 705, 701, 702)
		check(handlers, 702, 701, 704, 703, 705)
		check(search("handler_id", "DESC"), 703, 704, 701, 702, 705)
	}

	db.exec(t, `UPDATE project_actor_roles SET role_level=25 WHERE actor_id=$1`, firstActor)
	check(handlers, 701, 705, 704, 703, 702)
	db.exec(t, `UPDATE issues SET assignee_id=CASE legacy_issue_id WHEN 702 THEN 'retired-early-id' ELSE $1 END
		WHERE legacy_issue_id IN (702,703)`, secondActor)
	check(handlers, 701, 705, 704, 703, 702)
}
