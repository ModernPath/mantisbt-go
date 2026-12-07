package web

import (
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// UR-267-0 ordinary selection always redirects to the project-only workspace.
func TestOrdinaryProjectSelectionDiscardsFilterContext(t *testing.T) {
	db := openFilterDB(t)
	seedCoreSearch(t, db)
	active := db.search(t, db.session, "Quartz", "")
	path := projectsPath + "/" + pilotProject + "/select" + strings.TrimPrefix(active, workspacePath)
	selected := visit(db.server, http.MethodGet, path, "", db.session, nil)
	expectResponse(t, selected, http.StatusSeeOther, workspacePath+"?project="+pilotProject)
	if len(selected.Result().Cookies()) != 0 {
		t.Fatalf("ordinary selection set cookies: %v", selected.Header().Values("Set-Cookie"))
	}
}

// SR-129-0 keyed navigation preserves the authorized scope through the
// project picker. Moving to a different project cannot reuse that scoped key.
func TestCompatibilityProjectPickerRetainsAuthorizedContext(t *testing.T) {
	db := openFilterDB(t)
	seedCoreSearch(t, db)
	active := db.search(t, db.session, "Quartz", "")
	queue := visit(db.server, http.MethodGet, active, "", db.session, nil)
	extractLink := func(body, label string) string {
		t.Helper()
		value := regexp.MustCompile(`<a href="([^"]+)">` + regexp.QuoteMeta(label) + `</a>`).FindStringSubmatch(body)
		if len(value) != 2 {
			t.Fatalf("no link with label %q", label)
		}
		return html.UnescapeString(value[1])
	}
	pickerURL := extractLink(queue.Body.String(), "Choose project")
	if pickerURL != projectsPath+strings.TrimPrefix(active, workspacePath) {
		t.Fatalf("picker did not preserve the current canonical selection: %q", pickerURL)
	}
	picker := visit(db.server, http.MethodGet, pickerURL, "", db.session, nil)
	if picker.Code != 200 || extractLink(picker.Body.String(), "Back to current view") != active {
		t.Fatalf("picker did not provide safe return to filter: HTTP %d", picker.Code)
	}
	controls := []struct{ scope, location string }{{pilotProject, active}, {publicProject, workspacePath + "?project=" + publicProject}}
	for _, control := range controls {
		path := projectsPath + "/" + control.scope + "/select-filter-scope" + strings.TrimPrefix(active, workspacePath)
		if !strings.Contains(picker.Body.String(), `href="`+html.EscapeString(path)+`"`) {
			t.Fatalf("picker omitted the scoped selection link for project %s", control.scope)
		}
		response := visit(db.server, http.MethodGet, path, "", db.session, nil)
		expectResponse(t, response, http.StatusSeeOther, control.location)
	}
	session, ok, err := db.server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !ok {
		t.Fatalf("fixture session: %v", err)
	}
	refused := visit(db.server, http.MethodGet, pickerURL, "", session, nil)
	if refused.Code != 404 || refused.Body.String() != "Filter unavailable.\n" {
		t.Fatalf("picker crossed session isolation: %d %q", refused.Code, refused.Body.String())
	}
}
