package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/app"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

// SR-129-0: the compatibility highlight setting changes presentation only.
func TestCompatibilityPostgresHighlightUsesUpdatedTime(t *testing.T) {
	db := openFilterDB(t)
	config, provider := app.PilotCompatibility(20, false)
	config.Clock = func() time.Time {
		return time.Date(2025, time.January, 15, 12, 0, 0, 0, time.UTC)
	}
	provider.Config = config
	reader := reportingpostgres.NewQueue(db.pool, db.access, provider)
	db.server.AttachQueue(reader)
	if err := db.server.AttachCompatibilityFilters(config, db.store, reader); err != nil {
		t.Fatal(err)
	}
	for i, row := range []struct {
		created, updated string
	}{
		{"2025-01-15 11:59:00Z", "2025-01-15 05:59:59Z"},
		{"2025-01-15 11:58:00Z", "2025-01-15 06:00:00Z"},
		{"2025-01-15 01:04:00Z", "2025-01-15 06:00:01Z"},
		{"2025-01-15 01:03:00Z", "2025-01-15 11:30:00Z"},
	} {
		ordinal := i + 701
		db.insert(t, ordinal, pilotProject, pilotCategory, firstActor, "new", "public", row.created, row.updated, false)
		db.exec(t, "UPDATE issues SET legacy_issue_id=$1 WHERE id=$2", ordinal, workspaceFixtureID(ordinal))
	}

	check := func(location string, order []int, highlighted ...int) {
		t.Helper()
		response := visit(db.server, http.MethodGet, location, "", db.session, nil)
		expectResponse(t, response, http.StatusOK, "")
		body := response.Body.String()
		var ids []string
		for _, ordinal := range order {
			ids = append(ids, workspaceFixtureID(ordinal))
		}
		expectQueueIDs(t, body, ids...)
		expectWorkspaceText(t, body, `id="count-new">4<`)
		if strings.Count(body, `data-recently-changed="true"`) != len(highlighted) {
			t.Fatalf("unexpected number of highlighted rows at %s: got %d, want %d", location,
				strings.Count(body, `data-recently-changed="true"`), len(highlighted))
		}
		for _, ordinal := range highlighted {
			marker := fmt.Sprintf(`<tr data-issue-id="%s" data-recently-changed="true"`, workspaceFixtureID(ordinal))
			expectWorkspaceText(t, body, marker)
		}
	}

	check(workspacePath+"?"+db.scope+"&view=working", []int{704, 703, 702, 701}, 703, 704)
	check(workspacePath+"?"+db.scope, []int{701, 702, 703, 704})
	check(db.search(t, db.session, "", ""), []int{701, 702, 703, 704}, 703, 704)
	check(db.search(t, db.session, "", "&highlight_changed=-1"), []int{701, 702, 703, 704}, 703, 704)
	check(db.search(t, db.session, "", "&highlight_changed=1"), []int{701, 702, 703, 704}, 704)
	check(db.search(t, db.session, "", "&highlight_changed=0"), []int{701, 702, 703, 704})
	working := workspacePath + "?" + db.scope + "&view=working"
	form := db.action(t, working, db.session, "merge", url.Values{"highlight_changed": {"0"}})
	snapshot := db.submit(t, form, db.session)
	check(snapshot, []int{704, 703, 702, 701})
	check(working, []int{704, 703, 702, 701})
}
