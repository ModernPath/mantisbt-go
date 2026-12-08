package api_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	reportstore "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func attachEpic942Fixture(t *testing.T, f *tokenFixture) *reportstore.IssueReader {
	t.Helper()
	attachEpic966Fixture(t, f)
	if _, err := f.admin.Exec(context.Background(),
		"GRANT SELECT ON project_issue_write_policies TO "+f.role+"; "+
			"GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+f.role); err != nil {
		t.Fatalf("grant issue edit objects: %v", err)
	}
	reader := projectstore.New(f.pool)
	issueReader := reportstore.NewIssueReader(f.pool, reader, app.IssueProfiles{Identity: f.sessions})
	f.api.AttachIssueUpdater(issueReader)
	return issueReader
}

func nativeIssueReq(method, path, token, body string, headers http.Header) *http.Request {
	r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	r.TLS = &tls.ConnectionState{}
	r.Header.Set("Authorization", "Bearer "+token)
	for k, vs := range headers {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	return r
}

func TestNativeIssueConditionalPatchN1ToN4(t *testing.T) {
	f := openTokenFixture(t)
	_ = attachEpic942Fixture(t, f)

	const (
		projID  = "94200000-0000-4000-8000-000000000001"
		catID   = "94200000-0000-4000-8000-000000000002"
		issueID = "94200000-0000-4000-8000-000000000003"
	)
	f.exec(t, `INSERT INTO projects (id, name, enabled, is_public) VALUES ($1::uuid, 'N942', true, false)`, projID)
	f.exec(t, `INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($1::uuid, $2::uuid, 'Bug', true)`, catID, projID)
	f.exec(t, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1::uuid, $2, 70)`, projID, ownerID)
	f.exec(t, `INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility, priority, write_revision)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, 'Initial', 'Desc', 'Steps', 'Add', 'new', 'open', 'public', 30, 1)`,
		issueID, projID, catID, ownerID)

	tok := issueTestToken(t, f, ownerID, []string{projID}, []string{"issue-read", "issue-report"})

	// N1: GET returns strong ETag and shared representation (priority + nullable assignee).
	wGet1 := httptest.NewRecorder()
	f.handler.ServeHTTP(wGet1, nativeIssueReq(http.MethodGet, "/api/v1/issues/"+issueID, tok, "", nil))
	if wGet1.Code != http.StatusOK {
		t.Fatalf("GET issue: got %d (%s)", wGet1.Code, wGet1.Body.String())
	}
	etag1 := wGet1.Header().Get("ETag")
	if etag1 == "" || strings.HasPrefix(etag1, "W/") {
		t.Fatalf("expected strong ETag, got %q", etag1)
	}
	if !strings.Contains(wGet1.Body.String(), `"priority":30`) || !strings.Contains(wGet1.Body.String(), `"assignee":null`) {
		t.Fatalf("expected numeric priority and null assignee, got %s", wGet1.Body.String())
	}

	// N2: Stale, weak, wildcard, listed, repeated If-Match (even with malformed JSON) -> 412 + current ETag.
	for _, hdr := range [][]string{
		{`"stale-etag"`},
		{"W/" + etag1},
		{"*"},
		{etag1 + `, "other"`},
		{etag1, etag1},
	} {
		h := http.Header{"If-Match": hdr}
		wPre := httptest.NewRecorder()
		f.handler.ServeHTTP(wPre, nativeIssueReq(http.MethodPatch, "/api/v1/issues/"+issueID, tok, "{bad json", h))
		if wPre.Code != http.StatusPreconditionFailed || wPre.Header().Get("ETag") != etag1 {
			t.Fatalf("If-Match %v: got %d etag=%q, want 412 etag=%q", hdr, wPre.Code, wPre.Header().Get("ETag"), etag1)
		}
	}

	// N2: Unavailable issue exposes no ETag.
	wMissing := httptest.NewRecorder()
	f.handler.ServeHTTP(wMissing, nativeIssueReq(http.MethodPatch, "/api/v1/issues/94200000-0000-4000-8000-000000000999", tok, `{"summary":"X"}`, http.Header{"If-Match": {`"x"`}}))
	if wMissing.Code != http.StatusNotFound || wMissing.Header().Get("ETag") != "" {
		t.Fatalf("missing issue: got %d etag=%q, want 404 empty etag", wMissing.Code, wMissing.Header().Get("ETag"))
	}

	// N3: Malformed JSON, empty JSON, mismatched body id, unknown handler -> 400 / 422.
	for _, tc := range []struct {
		body string
		want int
	}{
		{"", http.StatusBadRequest},
		{"{bad", http.StatusBadRequest},
		{`{"id":"94200000-0000-4000-8000-000000000999","summary":"X"}`, http.StatusBadRequest},
		{`{"assignee":"unknown-actor"}`, http.StatusUnprocessableEntity},
	} {
		wBad := httptest.NewRecorder()
		f.handler.ServeHTTP(wBad, nativeIssueReq(http.MethodPatch, "/api/v1/issues/"+issueID, tok, tc.body, http.Header{"If-Match": {etag1}}))
		if wBad.Code != tc.want {
			t.Fatalf("bad patch %s: got %d, want %d (%s)", tc.body, wBad.Code, tc.want, wBad.Body.String())
		}
	}

	// N1: Valid conditional PATCH updates summary and priority, leaves omitted fields intact, matches GET bytes & ETag.
	wPatch := httptest.NewRecorder()
	f.handler.ServeHTTP(wPatch, nativeIssueReq(http.MethodPatch, "/api/v1/issues/"+issueID, tok, `{"summary":"Updated","priority":40}`, http.Header{"If-Match": {etag1}}))
	if wPatch.Code != http.StatusOK {
		t.Fatalf("valid PATCH: got %d (%s)", wPatch.Code, wPatch.Body.String())
	}
	etag2 := wPatch.Header().Get("ETag")
	if etag2 == "" || etag2 == etag1 {
		t.Fatalf("expected new ETag after update, got %q", etag2)
	}
	wGet2 := httptest.NewRecorder()
	f.handler.ServeHTTP(wGet2, nativeIssueReq(http.MethodGet, "/api/v1/issues/"+issueID, tok, "", nil))
	if wGet2.Code != http.StatusOK || wGet2.Header().Get("ETag") != etag2 || !bytes.Equal(wPatch.Body.Bytes(), wGet2.Body.Bytes()) {
		t.Fatalf("PATCH/GET mismatch: patchETag=%q getETag=%q", etag2, wGet2.Header().Get("ETag"))
	}

	// N3: Missing If-Match permits authorized update.
	wNoPre := httptest.NewRecorder()
	f.handler.ServeHTTP(wNoPre, nativeIssueReq(http.MethodPatch, "/api/v1/issues/"+issueID, tok, `{"summary":"UpdatedAgain"}`, nil))
	if wNoPre.Code != http.StatusOK {
		t.Fatalf("PATCH without If-Match: got %d (%s)", wNoPre.Code, wNoPre.Body.String())
	}
	etag3 := wNoPre.Header().Get("ETag")

	// N3: Read-only token (no issue-report scope) -> 403 insufficient_scope with no ETag.
	tokReadOnly := issueTestToken(t, f, ownerID, []string{projID}, []string{"issue-read"})
	wScope := httptest.NewRecorder()
	f.handler.ServeHTTP(wScope, nativeIssueReq(http.MethodPatch, "/api/v1/issues/"+issueID, tokReadOnly, `{"summary":"Denied"}`, http.Header{"If-Match": {etag3}}))
	if wScope.Code != http.StatusForbidden || wScope.Header().Get("ETag") != "" {
		t.Fatalf("read-only scope PATCH: got %d etag=%q, want 403 empty etag", wScope.Code, wScope.Header().Get("ETag"))
	}

	// N4: Interleaved represented non-edit change (e.g. history event without advancing write_revision) invalidates etag3 -> 412 with fresh ETag.
	f.exec(t, `INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1::uuid, $2, 'note_added')`, issueID, ownerID)
	wNonEdit := httptest.NewRecorder()
	f.handler.ServeHTTP(wNonEdit, nativeIssueReq(http.MethodPatch, "/api/v1/issues/"+issueID, tok, `{"summary":"AfterNonEdit"}`, http.Header{"If-Match": {etag3}}))
	if wNonEdit.Code != http.StatusPreconditionFailed || wNonEdit.Header().Get("ETag") == "" || wNonEdit.Header().Get("ETag") == etag3 {
		t.Fatalf("interleaved non-edit change: got %d etag=%q (old=%q)", wNonEdit.Code, wNonEdit.Header().Get("ETag"), etag3)
	}
	etag4 := wNonEdit.Header().Get("ETag")

	// N4: Concurrent PATCH serialization — first commit succeeds (200), second with former ETag gets 412 with fresh ETag.
	wWinner := httptest.NewRecorder()
	f.handler.ServeHTTP(wWinner, nativeIssueReq(http.MethodPatch, "/api/v1/issues/"+issueID, tok, `{"summary":"Winner"}`, http.Header{"If-Match": {etag4}}))
	if wWinner.Code != http.StatusOK {
		t.Fatalf("winner PATCH: got %d (%s)", wWinner.Code, wWinner.Body.String())
	}
	wLoser := httptest.NewRecorder()
	f.handler.ServeHTTP(wLoser, nativeIssueReq(http.MethodPatch, "/api/v1/issues/"+issueID, tok, `{"summary":"Loser"}`, http.Header{"If-Match": {etag4}}))
	if wLoser.Code != http.StatusPreconditionFailed || wLoser.Header().Get("ETag") != wWinner.Header().Get("ETag") {
		t.Fatalf("loser PATCH: got %d etag=%q, want 412 etag=%q", wLoser.Code, wLoser.Header().Get("ETag"), wWinner.Header().Get("ETag"))
	}

	// N4: Revoked token -> 401 with no ETag.
	tokRevoked := issueTestToken(t, f, ownerID, []string{projID}, []string{"issue-read", "issue-report"})
	f.exec(t, `DELETE FROM api_tokens WHERE owner_id=$1 AND id <> (SELECT id FROM api_tokens WHERE owner_id=$1 ORDER BY created_at ASC LIMIT 1)`, ownerID)
	wRevoked := httptest.NewRecorder()
	f.handler.ServeHTTP(wRevoked, nativeIssueReq(http.MethodPatch, "/api/v1/issues/"+issueID, tokRevoked, `{"summary":"Revoked"}`, http.Header{"If-Match": {wWinner.Header().Get("ETag")}}))
	if wRevoked.Code != http.StatusUnauthorized || wRevoked.Header().Get("ETag") != "" {
		t.Fatalf("revoked token PATCH: got %d etag=%q, want 401 empty etag", wRevoked.Code, wRevoked.Header().Get("ETag"))
	}

	f.exec(t, `CREATE OR REPLACE FUNCTION fail_native_history() RETURNS trigger AS $$
		BEGIN RAISE EXCEPTION 'injected native history failure'; END;
		$$ LANGUAGE plpgsql;
		CREATE TRIGGER fail_native_history_trig BEFORE INSERT ON issue_history
		FOR EACH ROW EXECUTE FUNCTION fail_native_history()`)
	wFail := httptest.NewRecorder()
	f.handler.ServeHTTP(wFail, nativeIssueReq(http.MethodPatch, "/api/v1/issues/"+issueID, tok, `{"summary":"RolledBack"}`, http.Header{"If-Match": {wWinner.Header().Get("ETag")}}))
	if wFail.Code != http.StatusServiceUnavailable {
		t.Fatalf("history failure status: got %d, want 503 (%s)", wFail.Code, wFail.Body.String())
	}
	var summary string
	if err := f.admin.QueryRow(context.Background(), `SELECT summary FROM issues WHERE id=$1::uuid`, issueID).Scan(&summary); err != nil || summary != "Winner" {
		t.Fatalf("expected rollback to Winner, got %q err=%v", summary, err)
	}
	_ = issues.Details{}
}
