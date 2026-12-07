package web

import (
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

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
		path := projectsPath + "/" + control.scope + "/select"
		link := regexp.MustCompile(`href="(` + regexp.QuoteMeta(path) + `[^"]*)"`).FindStringSubmatch(picker.Body.String())
		if len(link) != 2 {
			t.Fatalf("picker omitted authorized selection %s", control.scope)
		}
		response := visit(db.server, http.MethodGet, html.UnescapeString(link[1]), "", db.session, nil)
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
