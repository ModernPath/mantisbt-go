package web

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
	"net/http"
	"strings"
	"testing"
)

func TestWorkspaceQueueRejectsInvalidPage(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	for _, raw := range []string{"page=0", "page=", "page=01", "page=-1", "page=%ZZ", "page=1&page=%ZZ", "page=%ZZ&page=1", "page=9223372036854775808"} {
		t.Run(raw, func(t *testing.T) {
			got := visit(server, http.MethodGet, workspacePath+"?"+raw, "", session, nil)
			if got.Code != 400 || got.Body.String() != "Invalid queue page.\n" {
				t.Fatalf("invalid page %q returned HTTP %d: %s", raw, got.Code, strings.TrimSpace(got.Body.String()))
			}
		})
	}
}

func TestWorkspaceQueueNavigationAndPresentation(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	otherSession, accepted, err := server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatalf("second fixture session unavailable: %v", err)
	}
	first := "10000000-0000-4000-8000-000000000001"
	middle := "10000000-0000-4000-8000-000000000002"
	last := "10000000-0000-4000-8000-000000000003"
	rows := []reporting.Row{
		{ID: first, Summary: "Old sticky", Project: "Private", Status: "new"},
		{ID: middle, Summary: "Middle <issue>", Project: "Private", Status: "resolved"},
		{ID: last, Summary: "Last item", Project: "Private", Status: "new"},
	}
	reader := &queueFixture{data: reporting.Queue{
		Rows: rows, Settings: (reporting.Settings{Columns: []reporting.Column{"id", "invalid", "summary", "id"}, RefreshMinutes: 10}).Normalize(),
		Counts: reporting.Counts{New: 2, Resolved: 1}, Page: 2, Previous: 1, PageSize: 3, Total: 6,
	}}
	server.AttachQueue(reader)

	list := visit(server, http.MethodGet, workspacePath+"?page=2", "", session, nil)
	expectResponse(t, list, 200, "")
	for _, expected := range []string{
		`id="issue-queue"`, `<th scope="col">ID</th><th scope="col">Summary</th>`,
		`Middle &lt;issue&gt;`, `content="600;url=/workspace?page=2"`, `id="count-new">2<`,
		`id="count-resolved">1<`, `rel="prev" href="/workspace?page=1"`,
	} {
		expectWorkspaceText(t, list.Body.String(), expected)
	}
	if strings.Contains(list.Body.String(), "<th scope=\"col\">Status</th>") {
		t.Fatal("queue rendered an unconfigured status column")
	}
	cookies := list.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != navigationCookie || !cookies[0].Secure ||
		!cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode ||
		cookies[0].Path != "/workspace" || cookies[0].Domain != "" ||
		strings.Contains(cookies[0].Value, middle) {
		t.Fatalf("unexpected navigation cookie %v", cookies)
	}
	addNav := func(r *http.Request) { r.AddCookie(cookies[0]) }
	reader.data.Details = &issues.Details{ID: middle, Summary: "Inspector <title>", Description: "Description",
		Category: "Demo", Reporter: "reporter", Project: issues.IssueProject{Name: "Private"}, Status: "resolved", Resolution: "open", Visibility: "private",
		History: []issues.HistoryEvent{{Type: "created", Actor: "reporter"}}}
	open := visit(server, http.MethodGet, workspacePath+"?page=2&issue="+middle, "", session, addNav)
	expectResponse(t, open, 200, "")
	for _, expected := range []string{
		`id="issue-inspector"`, `Inspector &lt;title&gt;`, `data-issue-status="resolved"`, `data-issue-history`,
		`href="/workspace?issue=` + first + `&amp;page=2">Previous issue`,
		`href="/workspace?issue=` + last + `&amp;page=2">Next issue`,
	} {
		expectWorkspaceText(t, open.Body.String(), expected)
	}
	if strings.Contains(open.Body.String(), `http-equiv="refresh"`) {
		t.Fatal("refresh would dismiss a valid inspector")
	}

	tampered := *cookies[0]
	tampered.Value += "modified"
	wrongCookie := func(r *http.Request) { r.AddCookie(&tampered) }
	for _, control := range []struct {
		name, path, session string
		cookie              func(*http.Request)
	}{
		{"wrong session", workspacePath + "?page=2&issue=" + middle, otherSession, addNav},
		{"changed context", workspacePath + "?page=2&view=working&issue=" + middle, session, addNav},
		{"tampered", workspacePath + "?page=2&issue=" + middle, session, wrongCookie},
	} {
		t.Run(control.name, func(t *testing.T) {
			got := visit(server, http.MethodGet, control.path, "", control.session, control.cookie)
			if body := got.Body.String(); strings.Contains(body, ">Previous issue<") || strings.Contains(body, ">Next issue<") {
				t.Fatalf("unexpected navigation for %s", control.name)
			}
		})
	}
	reader.data.Rows = []reporting.Row{rows[2], rows[1], rows[0]}
	orderChanged := visit(server, http.MethodGet, workspacePath+"?page=2&issue="+middle, "", session, addNav)
	if body := orderChanged.Body.String(); strings.Contains(body, ">Previous issue<") || strings.Contains(body, ">Next issue<") {
		t.Fatal("stale navigation row order still supplied adjacency")
	}
	reader.data.Rows = rows[1:2]
	reader.data.Settings.RefreshMinutes = 0
	single := visit(server, http.MethodGet, workspacePath+"?page=2&issue="+middle, "", session, addNav)
	if body := single.Body.String(); strings.Contains(body, ">Previous issue<") || strings.Contains(body, ">Next issue<") ||
		strings.Contains(body, `http-equiv="refresh"`) {
		t.Fatal("singleton rendered adjacency or refresh")
	}
	entry := server.navigation.entries[cookies[0].Value]
	if !slices.Equal(entry.ids, []string{first, middle, last}) || entry.context != "/workspace?page=2" {
		t.Fatal("unexpected opaque key contents")
	}
	entry.expires = time.Unix(1, 0)
	server.navigation.entries[cookies[0].Value] = entry
	reader.data.Rows = rows
	expired := visit(server, http.MethodGet, workspacePath+"?page=2&issue="+middle, "", session, addNav)
	if body := expired.Body.String(); strings.Contains(body, ">Previous issue<") || strings.Contains(body, ">Next issue<") {
		t.Fatal("expired navigation key still granted adjacency")
	}
	reader.data.Details = nil
	for _, issue := range []string{"issue=", "issue=%ZZ", "issue=" + middle + "&issue=%ZZ", "issue=%ZZ&issue=" + middle} {
		unavailable := visit(server, http.MethodGet, workspacePath+"?page=2&"+issue, "", session, nil)
		expectWorkspaceText(t, unavailable.Body.String(), "Issue unavailable.")
		expectWorkspaceText(t, unavailable.Body.String(), "Old sticky")
		if reader.last.Issue != "" {
			t.Fatalf("invalid issue reached the repository: %q", reader.last.Issue)
		}
	}
	reader.data.Rows = nil
	empty := visit(server, http.MethodGet, workspacePath+"?page=2", "", session, addNav)
	if len(empty.Result().Cookies()) != 0 {
		t.Fatal("empty queue allocated a key")
	}
	reader.data.Rows = rows
	reader.data.Settings.Columns = []reporting.Column{reporting.Status}
	fallback := visit(server, http.MethodGet, workspacePath+"?page=2", "", session, nil)
	expectWorkspaceText(t, fallback.Body.String(), "Open issue</a>")
	liveCookie := fallback.Result().Cookies()[0]
	if _, exists := server.navigation.entries[liveCookie.Value]; !exists {
		t.Fatal("cannot verify removal of a missing navigation key")
	}
	server.sessions.End(session)
	if _, exists := server.navigation.entries[liveCookie.Value]; exists {
		t.Fatal("session invalidation retained a key")
	}
	signedOut := visit(server, http.MethodGet, workspacePath+"?page=%ZZ", "", session, addNav)
	expectResponse(t, signedOut, http.StatusSeeOther, signInPath)
}

func TestWorkspaceQueueStorageFailure(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	server.AttachQueue(&queueFixture{err: errors.New("private storage failure")})
	got := visit(server, http.MethodGet, workspacePath, "", session, nil)
	if got.Code != 500 || got.Body.String() != "Workspace unavailable.\n" || len(got.Result().Cookies()) != 0 {
		t.Fatalf("storage failure exposed partial response %d %q", got.Code, got.Body.String())
	}
}

type queueFixture struct {
	data reporting.Queue
	last reporting.Request
	err  error
}

func (r *queueFixture) ReadQueue(_ context.Context, req reporting.Request) (reporting.Queue, error) {
	r.last = req
	return r.data, r.err
}

func expectWorkspaceText(t *testing.T, body, text string) {
	t.Helper()
	if !strings.Contains(body, text) {
		t.Fatalf("workspace is missing %q in %s", text, body)
	}
}

func TestWorkspaceQueueNavigationLifetimeAndCapacity(t *testing.T) {
	store := issueNavigation{}
	binding := identity.SessionBinding{}
	now := time.Unix(1_735_689_600, 0)
	expiringSession := now.Add(3 * time.Minute)
	cookie, err := store.save(binding, "/workspace", []string{"issue"}, now, expiringSession)
	if err != nil || !cookie.Expires.Equal(expiringSession) {
		t.Fatalf("navigation key outlived its session: %v, %v", cookie, err)
	}
	for i := 1; i <= navigationCapacity; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		header, err := store.save(binding, fmt.Sprintf("/workspace?page=%d", i), []string{"issue"}, at, now.Add(8*time.Hour))
		if err != nil || !header.Expires.Equal(at.Add(15*time.Minute)) {
			t.Fatalf("navigation lifetime for entry %d: %v, %v", i, header, err)
		}
	}
	if len(store.entries) != navigationCapacity {
		t.Fatalf("navigation map has %d entries", len(store.entries))
	}
	if _, found := store.entries[cookie.Value]; found {
		t.Fatal("oldest navigation entry was not evicted")
	}
}

func TestWorkspaceQueueTemporaryRefreshRetainsCanonicalSelections(t *testing.T) {
	queue := reporting.Queue{
		Page: 2, PageSize: 20,
		Settings: (reporting.Settings{Columns: []reporting.Column{"disallowed"}, RefreshMinutes: 10}).Normalize(),
	}
	view := workspaceViewFrom(queue, reporting.Request{
		Project: pilotProject, View: "temporary", Filter: "opaque", Issue: "ignored",
	}, "Reporter", false, false)
	if view.Refresh != 600 || view.CurrentURL != "/workspace?filter=opaque&page=2&project="+pilotProject+"&view=temporary" {
		t.Fatalf("temporary refresh target = %d, %q", view.Refresh, view.CurrentURL)
	}
	if !slices.Equal(view.Headers, []string{"ID", "Summary", "Project", "Status"}) {
		t.Fatalf("unsupported column configuration used %v", view.Headers)
	}
}
