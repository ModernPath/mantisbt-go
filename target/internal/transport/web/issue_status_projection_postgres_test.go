package web

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

// Epic 943 S3. These PostgreSQL-backed routes apply the same authorized status
// projection to tab counts and filter membership without changing the saved values.
func TestIssueStatusPostgresOrdinaryAndNumericProjection(t *testing.T) {
	db := openFilterDB(t)
	for offset, status := range []string{"new", "feedback", "acknowledged", "confirmed", "in-progress", "resolved", "closed"} {
		db.issue(t, 901+offset, firstActor, status, "", "", "", status, "public")
	}
	db.issue(t, 908, firstActor, "Imported Feedback", "", "", "", "new", "public")
	db.issue(t, 909, firstActor, "Unmapped imported status", "", "", "", "feedback", "public")
	db.issue(t, 910, secondActor, "Private Feedback", "", "", "", "feedback", "private")
	db.exec(t, `UPDATE issues SET legacy_status=20 WHERE id=$1`, workspaceFixtureID(908))
	db.exec(t, `UPDATE issues SET legacy_status=999 WHERE id=$1`, workspaceFixtureID(909))

	expectStatusQueue(t, db, "", 1, 5, 1, 909, 908, 907, 906, 905, 904, 903, 902, 901)
	expectStatusQueue(t, db, "new", 1, 5, 1, 901)
	expectStatusQueue(t, db, "in-progress", 1, 5, 1, 908, 905, 904, 903, 902)
	expectStatusQueue(t, db, "resolved", 1, 5, 1, 906)
	for _, example := range []struct {
		status int
		ids    []int
	}{
		{10, []int{901}}, {20, []int{902, 908}}, {30, []int{903}}, {40, []int{904}},
		{50, []int{905}}, {80, []int{906}}, {90, []int{907}}, {999, []int{909}},
	} {
		location := db.search(t, db.session, "", fmt.Sprintf("&status%%5B%%5D=%d", example.status))
		db.results(t, location, db.session, example.ids...)
	}
}

func expectStatusQueue(t *testing.T, db filterDB, status string, newCount, progressCount, resolvedCount int, ids ...int) {
	t.Helper()
	path := workspacePath + "?" + db.scope
	if status != "" {
		path += "&status=" + status
	}
	response := visit(db.server, http.MethodGet, path, "", db.session, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("queue path %s returned %d: %s", path, response.Code, response.Body.String())
	}
	body := response.Body.String()
	for _, count := range []struct {
		id    string
		value int
	}{{"new", newCount}, {"in-progress", progressCount}, {"resolved", resolvedCount}} {
		label := fmt.Sprintf(`id="count-%s">%d</dd>`, count.id, count.value)
		if !strings.Contains(body, label) {
			t.Fatalf("queue %q did not contain %s", status, label)
		}
	}
	var want []string
	for _, id := range ids {
		want = append(want, workspaceFixtureID(id))
	}
	expectQueueIDs(t, body, want...)
}

// Epic 943 S3. Configured rank, rather than the numeric code or label, determines each owning project's bucket.
func TestIssueStatusPostgresConfiguredOwningProjectProjection(t *testing.T) {
	db := openFilterDB(t)
	db.access.IssueWritePolicy = projectpostgres.New(db.pool).IssueWritePolicy
	_, provider := app.PilotCompatibility(20, false)
	db.server.AttachQueue(reportingpostgres.NewQueue(db.pool, db.access, provider))
	db.exec(t, `INSERT INTO project_issue_write_policies(project_id,statuses,lifecycle) VALUES
		($1,'[{"key":"new","code":10},{"key":"feedback","code":20},{"key":"in-progress","code":50},
		{"key":"workflow-65","code":65},{"key":"resolved","code":80},{"key":"workflow-75","code":75},
		{"key":"closed","code":90},{"key":"workflow-95","code":95}]',
		'{"resolution_order":[10,20,30,35],"resolution_keys":
		{"10":"open","20":"fixed","30":"reopened","35":"superseded"}}'),
		($2,'[{"key":"new","code":10},{"key":"feedback","code":20},{"key":"in-progress","code":50},
		{"key":"resolved","code":80},{"key":"workflow-65","code":65},{"key":"closed","code":90}]','{}')`,
		pilotProject, publicProject)
	db.issue(t, 921, firstActor, "Custom active", "", "", "", "workflow-65", "public")
	db.issue(t, 922, firstActor, "Custom resolved with a lower numeric code", "", "", "", "workflow-75", "public")
	db.issue(t, 923, firstActor, "Custom closed", "", "", "", "workflow-95", "public")
	db.issue(t, 924, firstActor, "Imported custom active", "", "", "", "new", "public")
	db.insert(t, 925, publicProject, foreignCategory, firstActor, "workflow-65", "public", "2025-01-15", "2025-01-15", false)
	db.issue(t, 926, secondActor, "Private custom active", "", "", "", "workflow-65", "private")
	db.exec(t, `UPDATE issues SET legacy_status=65 WHERE id=$1`, workspaceFixtureID(924))
	db.exec(t, `UPDATE issues SET resolution='superseded' WHERE id=$1`, workspaceFixtureID(922))

	expectStatusQueue(t, db, "", 0, 2, 1, 924, 923, 922, 921)
	expectStatusQueue(t, db, "new", 0, 2, 1)
	expectStatusQueue(t, db, "in-progress", 0, 2, 1, 924, 921)
	expectStatusQueue(t, db, "resolved", 0, 2, 1, 922)
	for _, example := range []struct {
		selector string
		ids      []int
	}{
		{"&status%5B%5D=65", []int{921, 924}}, {"&status%5B%5D=75", []int{922}},
		{"&status%5B%5D=95", []int{923}}, {"&resolution%5B%5D=35", []int{922}},
	} {
		location := db.search(t, db.session, "", example.selector)
		db.results(t, location, db.session, example.ids...)
	}

	unscoped := db
	unscoped.scope = ""
	expectStatusQueue(t, unscoped, "in-progress", 0, 2, 2, 924, 921)
	expectStatusQueue(t, unscoped, "resolved", 0, 2, 2, 925, 922)
	response := visit(db.server, http.MethodGet, workspacePath+"?"+db.scope, "", db.session, nil)
	const resolvedCell = "<td>workflow-75</td>"
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), resolvedCell) ||
		strings.Count(response.Body.String(), "<td>workflow-65</td>") != 2 {
		t.Fatalf("queue did not render exact canonical names for both native and imported rows: HTTP %d", response.Code)
	}
}
