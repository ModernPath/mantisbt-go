package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/app"
	identitypostgres "mantisbtmodern.local/pilot/internal/identity/postgres"
	"mantisbtmodern.local/pilot/internal/issues"
)

func TestReportContinuationSignedOutStartsTypedSignIn(t *testing.T) {
	server, _, _, _ := reportFixture(t)
	start := reportEntryPath + "?project=" + pilotProject
	const typedSignIn = "/workspace/report-issue/sign-in"
	const oldSignInQuery = "?continue=report-issue"
	expectResponse(t, visit(server, http.MethodGet, start, "", "", nil), http.StatusNotFound, "")
	expectResponse(t, visit(server, http.MethodGet, typedSignIn, "", "", nil), http.StatusNotFound, "")
	expectResponse(t, visit(server, http.MethodPost, typedSignIn, credentials("reporter", testPassword), "", nil), http.StatusNotFound, "")
	server.AttachReportContinuation(nil)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	server.reportContinuation.now = func() time.Time { return now }
	pending := func(project string) (*http.Cookie, url.Values) {
		t.Helper()
		got := visit(server, http.MethodGet, reportEntryPath+"?project="+project, "", "", nil)
		expectResponse(t, got, http.StatusSeeOther, typedSignIn)
		cookies := got.Result().Cookies()
		if len(cookies) != 1 || cookies[0].Name != reportIntentCookie || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].Domain != "" {
			t.Fatal("intent cookie is not bound to the browser host")
		}
		cookie := cookies[0]
		form := visit(server, http.MethodGet, typedSignIn, "", "", func(r *http.Request) { r.AddCookie(cookie) })
		expectResponse(t, form, http.StatusOK, "")
		if !strings.Contains(form.Body.String(), `action="`+typedSignIn+`"`) {
			t.Fatal("continuation form did not post to the typed sign-in route")
		}
		values, _ := url.ParseQuery(credentials("reporter", testPassword))
		values.Set("report_intent", reportTestField(t, form.Body.String(), "report_intent"))
		return cookie, values
	}
	signIn := func(path string, cookie *http.Cookie, values url.Values, location string) {
		t.Helper()
		got := visit(server, http.MethodPost, path, values.Encode(), "", func(r *http.Request) {
			if cookie != nil {
				r.AddCookie(cookie)
			}
		})
		expectResponse(t, got, http.StatusSeeOther, location)
	}
	first, startForm := pending(pilotProject)
	firstCookie := func(r *http.Request) { r.AddCookie(first) }
	ordinaryCredentials := credentials("reporter", testPassword)
	oldGet := visit(server, http.MethodGet, signInPath+oldSignInQuery, "", "", firstCookie)
	expectResponse(t, oldGet, http.StatusOK, "")
	if !strings.Contains(oldGet.Body.String(), `action="`+signInPath+`"`) || strings.Contains(oldGet.Body.String(), "report_intent") {
		t.Fatal("ordinary sign-in GET rendered a continuation form")
	}
	for _, refused := range []struct{ path, body string }{
		{signInPath + oldSignInQuery, ordinaryCredentials},
		{signInPath, startForm.Encode()},
		{typedSignIn + "?ignored=1", startForm.Encode()},
		{typedSignIn + "?", startForm.Encode()},
	} {
		got := visit(server, http.MethodPost, refused.path, refused.body, "", firstCookie)
		expectResponse(t, got, http.StatusBadRequest, "")
		if len(got.Result().Cookies()) != 0 {
			t.Fatal("malformed sign-in set or cleared a cookie")
		}
	}
	for _, query := range []string{"?ignored=1", "?"} {
		expectResponse(t, visit(server, http.MethodGet, typedSignIn+query, "", "", firstCookie), http.StatusBadRequest, "")
	}
	wrongOrigin := visit(server, http.MethodPost, typedSignIn, startForm.Encode(), "", func(r *http.Request) {
		r.AddCookie(first)
		r.Header.Set("Origin", "https://example.com")
	})
	expectResponse(t, wrongOrigin, http.StatusForbidden, "")
	second, secondForm := pending(publicProject)
	secondCookie := func(r *http.Request) { r.AddCookie(second) }
	wrongPassword := func(values url.Values) string {
		t.Helper()
		wrong, err := url.ParseQuery(values.Encode())
		if err != nil {
			t.Fatal(err)
		}
		wrong.Set("password", "wrong-password")
		return wrong.Encode()
	}
	staleRetry := visit(server, http.MethodPost, typedSignIn, wrongPassword(startForm), "", secondCookie)
	expectResponse(t, staleRetry, http.StatusUnauthorized, "")
	if strings.Contains(staleRetry.Body.String(), `name="report_intent"`) || len(staleRetry.Result().Cookies()) != 0 {
		t.Fatal("an older tab's failed sign-in acquired or altered the newer report intent")
	}
	if !strings.Contains(staleRetry.Body.String(), `action="`+signInPath+`"`) {
		t.Fatal("the stale tab retry did not fall back to ordinary sign-in")
	}
	olderRetry, _ := url.ParseQuery(ordinaryCredentials)
	signIn(signInPath, second, olderRetry, workspacePath)
	newerRetry := visit(server, http.MethodPost, typedSignIn, wrongPassword(secondForm), "", secondCookie)
	expectResponse(t, newerRetry, http.StatusUnauthorized, "")
	if reportTestField(t, newerRetry.Body.String(), "report_intent") != secondForm.Get("report_intent") ||
		!strings.Contains(newerRetry.Body.String(), `action="`+typedSignIn+`"`) || len(newerRetry.Result().Cookies()) != 0 {
		t.Fatal("a matching wrong-password retry did not keep its original proof and route")
	}
	signIn(typedSignIn, nil, startForm, workspacePath)
	signIn(typedSignIn, second, startForm, workspacePath)
	signIn(typedSignIn, second, secondForm, reportEntryURL(publicProject))
	signIn(typedSignIn, first, startForm, start)
	signIn(typedSignIn, first, startForm, workspacePath)
	expired, expiredForm := pending(pilotProject)
	now = now.Add(reportIntentDuration)
	signIn(typedSignIn, expired, expiredForm, workspacePath)
	ordinary, ordinaryPendingForm := pending(pilotProject)
	ordinaryLogin := visit(server, http.MethodPost, signInPath, ordinaryCredentials, "", func(r *http.Request) { r.AddCookie(ordinary) })
	expectResponse(t, ordinaryLogin, http.StatusSeeOther, workspacePath)
	cookies := ordinaryLogin.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != sessionCookie {
		t.Fatal("ordinary sign-in changed the pending report cookie")
	}
	signIn(typedSignIn, ordinary, ordinaryPendingForm, start)
	expectResponse(t, visit(server, http.MethodGet, "/workspace/report-issue?next=https://example.com", "", "", nil), http.StatusBadRequest, "")
}

func reportTestField(t *testing.T, html, field string) string {
	t.Helper()
	matches := regexp.MustCompile(`name="` + field + `" value="([^"]+)"`).FindStringSubmatch(html)
	if len(matches) != 2 {
		t.Fatalf("missing %s form field", field)
	}
	return matches[1]
}

func TestReportContinuationPostgresPreference(t *testing.T) {
	fixtureFile := os.Getenv("MANTIS_REPORT_CONTINUATION_FIXTURE_SQL")
	if fixtureFile == "" {
		t.Skip("set MANTIS_REPORT_CONTINUATION_FIXTURE_SQL to the guarded report continuation fixture")
	}
	db, reader := projectDB(t)
	fixture, err := os.ReadFile(fixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	db.exec(t, string(fixture))
	db.exec(t, `INSERT INTO report_rehearsal_project_parents(project_id,parent_id) VALUES ($1,$2)`, pilotProject, publicProject)
	server, session, observer := verifyProjectSessions(t)
	if err := server.AttachReporting(issues.NewReporting(app.ReportingProjects{Reader: reader}, db.store)); err != nil {
		t.Fatal(err)
	}
	server.AttachReportContinuation(identitypostgres.NewReportPreferences(db.pool, reader))
	open := func(token, project string) *http.Response {
		return visit(server, http.MethodGet, reportEntryURL(project), "", token, nil).Result()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	preference := func(want string) {
		t.Helper()
		var got string
		err := db.admin.QueryRow(ctx, `SELECT COALESCE((SELECT project_id::text FROM report_rehearsal_preferences WHERE actor_id=$1),'')`, firstActor).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("actor preference = %q, want %q (%v)", got, want, err)
		}
	}
	choose := visit(server, http.MethodGet, reportEntryPath, "", session, nil)
	expectResponse(t, choose, http.StatusOK, "")
	if !strings.Contains(choose.Body.String(), `data-report-continuation-project="`+pilotProject+`"`) ||
		strings.Contains(choose.Body.String(), `data-report-continuation-project="`+publicProject+`"`) ||
		!strings.Contains(choose.Body.String(), `name="make_default"`) {
		t.Fatal("chooser must offer the active nested leaf and its visible top-level default")
	}
	proof := reportTestField(t, choose.Body.String(), "form_token")
	selected := url.Values{"project": {pilotProject}, "form_token": {proof}}
	post := func(token string, modify func(*http.Request)) *http.Response {
		return visit(server, http.MethodPost, reportEntryPath, selected.Encode(), token, modify).Result()
	}
	assert := func(response *http.Response, status int, location string) {
		t.Helper()
		if response.StatusCode != status || response.Header.Get("Location") != location {
			t.Fatalf("status=%d location=%q, want %d %q", response.StatusCode, response.Header.Get("Location"), status, location)
		}
	}
	assert(open(observer, ""), http.StatusSeeOther, canonicalReportURL(publicProject))
	assert(post(session, nil), http.StatusSeeOther, canonicalReportURL(pilotProject))
	preference("")
	selected.Set("make_default", "1")
	assert(post(observer, nil), http.StatusForbidden, "")
	assert(post(session, func(r *http.Request) { r.Header.Set("Origin", "https://example.com") }), http.StatusForbidden, "")
	preference("")
	assert(post(session, nil), http.StatusSeeOther, canonicalReportURL(pilotProject))
	preference(publicProject)
	fresh := visit(server, http.MethodPost, signInPath, credentials("reporter", testPassword), "", nil)
	expectResponse(t, fresh, http.StatusSeeOther, workspacePath)
	freshSession := fresh.Result().Cookies()[0].Value
	assert(open(freshSession, ""), http.StatusSeeOther, canonicalReportURL(publicProject))
	assert(open(freshSession, pilotProject), http.StatusSeeOther, canonicalReportURL(pilotProject))
	expectResponse(t, visit(server, http.MethodGet, canonicalReportURL(pilotProject), "", freshSession, nil), http.StatusOK, "")

	// Hold the project authorization gate while the authenticated preference POST starts.
	// The same gate protects owner-only access edits from interleaving with validation and write.
	lock, err := db.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('report-continuation-authority:' || current_schema()::text,0))`); err != nil {
		t.Fatal(err)
	}
	pgObserver, err := pgx.ConnectConfig(ctx, db.admin.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer pgObserver.Close(context.Background())
	result := make(chan *http.Response, 1)
	go func() { result <- post(session, nil) }()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var blocked bool
		if err := pgObserver.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE application_name=$1 AND wait_event='advisory')`, db.schema).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case early := <-result:
			t.Fatalf("signed selection completed before authority gate release: %d", early.StatusCode)
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("signed selection did not reach the authority gate")
		}
	}
	if _, err := lock.Exec(ctx, `UPDATE projects SET is_public=false WHERE id=$1`, publicProject); err != nil {
		t.Fatal(err)
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	assert(<-result, http.StatusForbidden, "")
	preference(publicProject)
	assert(open(freshSession, ""), http.StatusSeeOther, canonicalReportURL(pilotProject))
	db.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	assert(open(freshSession, ""), http.StatusForbidden, "")
	preference(publicProject)
}
