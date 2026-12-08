package web

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	reportstore "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/operations"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

type stubLegacyProfiles struct{}

func (stubLegacyProfiles) Username(actorID string) (string, bool) { return actorID, true }

func TestLegacyLinksResolveAndRefusals(t *testing.T) {
	db := openReportingDB(t)
	ctx := context.Background()

	const (
		actorAuth   = "actor-auth"
		actorDenied = "actor-denied"
		projID      = "10000000-0000-4000-8000-000000000051"
		catID       = "10000000-0000-4000-8000-000000000052"
		issPub      = "20000000-0000-4000-8000-000000000051"
		issPriv     = "20000000-0000-4000-8000-000000000052"
		attID       = "30000000-0000-4000-8000-000000000051"
	)

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO projects (id, name, enabled, is_public, legacy_project_id) VALUES ($1::uuid, 'Legacy Proj', true, false, 77)`, []any{projID}},
		{`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($1::uuid, $2::uuid, 'General', true)`, []any{catID, projID}},
		{`INSERT INTO project_actor_roles (actor_id, role_level) VALUES ($1, 25), ($2, 25)`, []any{actorAuth, actorDenied}},
		{`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1::uuid, $2, 25)`, []any{projID, actorAuth}},
		{`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility, legacy_issue_id) VALUES
			($1::uuid, $3::uuid, $4::uuid, $5, 'Pub', 'D', '', '', 'new', 'open', 'public', 7001),
			($2::uuid, $3::uuid, $4::uuid, $5, 'Priv', 'D', '', '', 'new', 'open', 'private', 7002)`, []any{issPub, issPriv, projID, catID, actorAuth}},
		{`INSERT INTO issue_attachments (id, issue_id, uploader_id, filename, media_type, byte_count, bytes) VALUES ($1::uuid, $2::uuid, $3, 'a.txt', 'text/plain', 2, 'ok')`, []any{attID, issPub, actorAuth}},
		{`INSERT INTO migration_runs (run_id, source_instance, transform_version, manifest_sha256, status, started_at) VALUES ('40000000-0000-4000-8000-000000000001'::uuid, 'legacy-1', 1, repeat('a', 64), 'completed', now())`, nil},
		{`INSERT INTO migration_key_map (source_instance, entity_group, source_key, target_id, payload_sha256, run_id) VALUES ('legacy-1', 'attachments', '8801', $1, repeat('b', 64), '40000000-0000-4000-8000-000000000001'::uuid)`, []any{attID}},
	} {
		if _, err := db.admin.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed legacy links: %v", err)
		}
	}

	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatalf("verifier: %v", err)
	}
	sessions, err := identity.New([]identity.Account{
		{ID: actorAuth, Username: actorAuth, DisplayName: actorAuth, Verifier: string(hash), Enabled: true},
		{ID: actorDenied, Username: actorDenied, DisplayName: actorDenied, Verifier: string(hash), Enabled: true},
	}, time.Now)
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}
	projReader := projectstore.New(db.pool)
	issueReader := reportstore.NewIssueReader(db.pool, projReader, stubLegacyProfiles{})
	srv := New(sessions, testAuthority, testOrigin)
	srv.AttachProjects(projReader)
	srv.AttachIssueRead(issues.NewReading(issueReader))
	srv.AttachAttachmentReader(issueReader)
	srv.AttachLegacyLinks(operations.NewLegacyLinkStore(db.pool))

	signInCookie := func(username string) string {
		form := url.Values{"username": {username}, "password": {testPassword}}.Encode()
		r := httptest.NewRequest(http.MethodPost, testOrigin+signInPath, strings.NewReader(form))
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", testOrigin)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		for _, c := range w.Result().Cookies() {
			if c.Name == sessionCookie {
				return c.Value
			}
		}
		t.Fatalf("sign in %s failed: code=%d body=%s", username, w.Code, w.Body.String())
		return ""
	}
	sessAuth := signInCookie(actorAuth)
	sessDenied := signInCookie(actorDenied)

	req := func(path, cookie string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, testOrigin+path, nil)
		r.TLS = &tls.ConnectionState{}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}

	// 1. Unauthenticated -> 303 to /workspace/sign-in.
	if w := req("/view.php?id=7001", ""); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/workspace/sign-in" {
		t.Fatalf("unauthenticated: code=%d loc=%q", w.Code, w.Header().Get("Location"))
	}

	// 2. Authorized redirects: view.php, bug_view_page.php, file_download.php, view_all_bug_page.php.
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/view.php?id=7001", "/workspace?issue=" + issPub},
		{"/bug_view_page.php?bug_id=7001", "/workspace?issue=" + issPub},
		{"/file_download.php?file_id=8801", "/workspace/api/issues/" + issPub + "/attachments/" + attID + "/content"},
		{"/view_all_bug_page.php?project_id=77", "/workspace?project=" + projID},
	} {
		w := req(tc.path, sessAuth)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != tc.want {
			t.Fatalf("%s: code=%d loc=%q want=%q", tc.path, w.Code, w.Header().Get("Location"), tc.want)
		}
	}

	// 3. Denied/private/missing/malformed -> uniform 404 without target UUID disclosure.
	for _, bad := range []string{"/view.php?id=7002", "/view.php?id=999999", "/view.php?id=abc", "/file_download.php?file_id=8801"} {
		w := req(bad, sessDenied)
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), issPriv) || strings.Contains(w.Body.String(), issPub) {
			t.Fatalf("refusal %s: code=%d body=%q", bad, w.Code, w.Body.String())
		}
	}
}
