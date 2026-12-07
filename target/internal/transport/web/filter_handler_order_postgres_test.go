package web

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"
)

// EC-5: assignee visibility applies to project-scoped order and navigation.
func TestCompatibilityPostgresHandlerSortRespectsVisibility(t *testing.T) {
	db := openConfiguredFilterDBWithActorSort(t, 2, false, map[string]string{
		firstActor: "actor-fixture-1", "amber": "amber", "charlie": "charlie", "delta": "delta", "zebra": "zebra",
	})
	for i := 701; i <= 706; i++ {
		db.issue(t, i, firstActor, fmt.Sprintf("Handler sort issue %d", i), "", "", "", "new", "public")
	}
	db.exec(t, `INSERT INTO workspace_filter_policies (scope,handler_threshold) VALUES ($1,55);
		UPDATE issues SET assignee_id=assignments.actor
		FROM (VALUES (701,$2), (702,'amber'), (703,'charlie'), (704,'delta'), (705,'zebra')) assignments(ordinal,actor)
		WHERE issues.legacy_issue_id=assignments.ordinal`, pilotProject, firstActor)

	pageIDs := func(location string) [][]string {
		t.Helper()
		var pages [][]string
		for number := 1; number <= 3; number++ {
			response := visit(db.server, http.MethodGet, fmt.Sprintf("%s&page=%d", location, number), "", db.session, nil)
			expectResponse(t, response, http.StatusOK, "")
			ids := queueRowIDs(response.Body.String())
			if len(ids) != 2 {
				t.Fatalf("page %d contains %d visible issues, want 2", number, len(ids))
			}
			pages = append(pages, ids)
		}
		return pages
	}
	expected := func(ordinals ...int) [][]string {
		var pages [][]string
		for i := 0; i < len(ordinals); i += 2 {
			pages = append(pages, []string{workspaceFixtureID(ordinals[i]), workspaceFixtureID(ordinals[i+1])})
		}
		return pages
	}

	ascending := db.searchHandlerOrder(t, "ASC")
	descending := db.searchHandlerOrder(t, "DESC")
	before := pageIDs(ascending)
	beforeDescending := pageIDs(descending)
	db.exec(t, `UPDATE issues SET assignee_id=CASE legacy_issue_id WHEN 702 THEN 'zebra' WHEN 705 THEN 'amber' END
		WHERE legacy_issue_id IN (702,705)`)
	after := pageIDs(ascending)
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("hidden assignee changes changed authorized pages: before %v, after %v", before, after)
	}
	if got := pageIDs(descending); !reflect.DeepEqual(got, beforeDescending) {
		t.Fatalf("hidden assignee changes changed authorized descending pages: before %v, after %v", beforeDescending, got)
	}
	wantMasked := expected(701, 706, 705, 704, 703, 702)
	if !reflect.DeepEqual(after, wantMasked) {
		t.Fatalf("masked order = %v, want self then stable queue order %v", after, wantMasked)
	}

	db.exec(t, "UPDATE project_actor_roles SET role_level=55 WHERE actor_id=$1", firstActor)
	wantVisible := expected(701, 705, 703, 704, 702, 706)
	if got := pageIDs(ascending); !reflect.DeepEqual(got, wantVisible) {
		t.Fatalf("visible ascending order = %v, want %v", got, wantVisible)
	}
	wantReverse := expected(702, 704, 703, 705, 701, 706)
	if got := pageIDs(descending); !reflect.DeepEqual(got, wantReverse) {
		t.Fatalf("visible descending order = %v, want %v", got, wantReverse)
	}
}

func (db filterDB) searchHandlerOrder(t *testing.T, direction string) string {
	t.Helper()
	response := visit(db.server, http.MethodGet, searchFilterPath+"?"+db.scope+"&sort=handler_id&dir="+direction,
		"", db.session, filterNavigation)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") == "" {
		t.Fatalf("handler sort allocation returned HTTP %d: %s", response.Code, response.Body.String())
	}
	return response.Header().Get("Location")
}
