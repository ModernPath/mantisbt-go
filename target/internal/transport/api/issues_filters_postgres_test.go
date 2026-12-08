package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	reportstore "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/internal/reporting"
	queuestore "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

func attachEpic966Fixture(t *testing.T, f *tokenFixture) {
	t.Helper()
	if _, err := f.admin.Exec(context.Background(),
		"GRANT INSERT, UPDATE, DELETE ON issues, issue_history, issue_submission_receipts TO "+f.role+"; "+
			"GRANT USAGE ON ALL SEQUENCES IN SCHEMA "+f.schema+" TO "+f.role); err != nil {
		t.Fatalf("grant issue write tables: %v", err)
	}
	reader := projectstore.New(f.pool)
	issueReader := reportstore.NewIssueReader(f.pool, reader, app.IssueProfiles{Identity: f.sessions})
	issueReporting := issues.NewReporting(app.ReportingProjects{Reader: reader}, reportstore.New(f.pool))
	issueReading := issues.NewReading(issueReader)
	queueAccess := app.QueueAccess(reader, issueReader)
	_, provider := app.PilotCompatibility(20, false)
	search := app.NewIntegrationSearch(queuestore.NewIntegrationSearch(f.pool, queueAccess, provider), app.IssueProfiles{Identity: f.sessions})
	f.api.AttachIssues(issueReporting, issueReading)
	f.api.AttachFilters(search)
}

func issueTestToken(t *testing.T, f *tokenFixture, owner string, projects []string, ops []string) string {
	t.Helper()
	issued, err := f.tokens.Create(context.Background(), identity.CreateRequest{
		Owner:      owner,
		Name:       fmt.Sprintf("epic966-%d", time.Now().UnixNano()),
		Projects:   projects,
		Operations: ops,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	return issued.Value
}

func seedCategory(t *testing.T, f *tokenFixture, projectID, catID, name string, enabled bool) {
	t.Helper()
	if _, err := f.admin.Exec(context.Background(),
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($1::uuid, $2::uuid, $3, $4) ON CONFLICT (id) DO NOTHING`,
		catID, projectID, name, enabled); err != nil {
		t.Fatalf("seed category: %v", err)
	}
}

func TestNativeIssueCreateReceiptAndRefusals(t *testing.T) {
	f := openTokenFixture(t)
	attachEpic966Fixture(t, f)
	ctx := context.Background()

	const (
		catEnabled  = "c1000000-0000-4000-8000-000000000001"
		catDisabled = "c1000000-0000-4000-8000-000000000002"
	)
	if _, err := f.admin.Exec(ctx,
		`UPDATE projects SET initial_status='new', initial_resolution='open', initial_visibility='public' WHERE id=$1::uuid`, p1); err != nil {
		t.Fatalf("set project defaults: %v", err)
	}
	seedCategory(t, f, p1, catEnabled, "General", true)
	seedCategory(t, f, p1, catDisabled, "Disabled", false)

	tokFull := issueTestToken(t, f, ownerID, []string{p1}, []string{"issue-report", "issue-read"})
	tokReportOnly := issueTestToken(t, f, ownerID, []string{p1}, []string{"issue-report"})

	body := fmt.Sprintf(`{"project":{"id":%q},"category":{"id":%q},"summary":"Native create","description":"Desc","steps_to_reproduce":"Steps","additional_information":"Extra"}`, p1, catEnabled)

	// 1. First report with issue-report + issue-read -> 201 with receipt, issue, Location.
	w1 := f.native(http.MethodPost, "/api/v1/issues", "Bearer "+tokFull, body, func(r *http.Request) {
		r.Header.Set("Idempotency-Key", "k-1")
	})
	if w1.Code != http.StatusCreated {
		t.Fatalf("create 1 status=%d body=%s", w1.Code, w1.Body.String())
	}
	var res1 struct {
		Receipt string          `json:"receipt"`
		Issue   *issues.Details `json:"issue"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &res1); err != nil || res1.Receipt == "" || res1.Issue == nil {
		t.Fatalf("unexpected response 1: %s err=%v", w1.Body.String(), err)
	}
	if gotLoc := w1.Header().Get("Location"); gotLoc != "/api/v1/issues/"+res1.Issue.ID {
		t.Fatalf("expected Location /api/v1/issues/%s, got %q", res1.Issue.ID, gotLoc)
	}

	// 2. Retry with same key -> same receipt and issue, 1 DB row.
	w2 := f.native(http.MethodPost, "/api/v1/issues", "Bearer "+tokFull, body, func(r *http.Request) {
		r.Header.Set("Idempotency-Key", "k-1")
	})
	if w2.Code != http.StatusCreated {
		t.Fatalf("retry status=%d body=%s", w2.Code, w2.Body.String())
	}
	var res2 struct {
		Receipt string          `json:"receipt"`
		Issue   *issues.Details `json:"issue"`
	}
	_ = json.Unmarshal(w2.Body.Bytes(), &res2)
	if res2.Receipt != res1.Receipt || res2.Issue == nil || res2.Issue.ID != res1.Issue.ID {
		t.Fatalf("retry mismatch: %+v vs %+v", res2, res1)
	}

	// 3. Different summary with same key -> 409 conflict.
	conflictBody := fmt.Sprintf(`{"project":{"id":%q},"category":{"id":%q},"summary":"Changed summary","description":"Desc"}`, p1, catEnabled)
	w3 := f.native(http.MethodPost, "/api/v1/issues", "Bearer "+tokFull, conflictBody, func(r *http.Request) {
		r.Header.Set("Idempotency-Key", "k-1")
	})
	if w3.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict, got %d body=%s", w3.Code, w3.Body.String())
	}

	// 4. Token with issue-report alone -> 201 with receipt only, no issue, no Location.
	w4 := f.native(http.MethodPost, "/api/v1/issues", "Bearer "+tokReportOnly, body, func(r *http.Request) {
		r.Header.Set("Idempotency-Key", "k-2")
	})
	if w4.Code != http.StatusCreated {
		t.Fatalf("report-only status=%d body=%s", w4.Code, w4.Body.String())
	}
	var raw4 map[string]any
	_ = json.Unmarshal(w4.Body.Bytes(), &raw4)
	if raw4["receipt"] == "" || raw4["issue"] != nil || w4.Header().Get("Location") != "" {
		t.Fatalf("expected receipt-only response, got %s Location=%q", w4.Body.String(), w4.Header().Get("Location"))
	}

	// 5. Refusals: missing Idempotency-Key -> 400; >16384 bytes -> 400; field error -> 422; invisible project -> 404; out-of-scope project -> 403.
	if w := f.bearer(http.MethodPost, "/api/v1/issues", tokFull, body); w.Code != http.StatusBadRequest {
		t.Fatalf("missing key: got %d", w.Code)
	}
	oversize := `{"summary":"` + strings.Repeat("a", 17000) + `"}`
	if w := f.native(http.MethodPost, "/api/v1/issues", "Bearer "+tokFull, oversize, func(r *http.Request) {
		r.Header.Set("Idempotency-Key", "k-big")
	}); w.Code != http.StatusBadRequest {
		t.Fatalf("oversize: got %d", w.Code)
	}
	badField := fmt.Sprintf(`{"project":{"id":%q},"category":{"id":%q},"summary":"line1\nline2","description":"Desc"}`, p1, catEnabled)
	if w := f.native(http.MethodPost, "/api/v1/issues", "Bearer "+tokFull, badField, func(r *http.Request) {
		r.Header.Set("Idempotency-Key", "k-422")
	}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("field error: got %d body=%s", w.Code, w.Body.String())
	}
	invisibleProj := fmt.Sprintf(`{"project":{"id":%q},"category":{"id":%q},"summary":"x","description":"d"}`, p3, catEnabled)
	if w := f.native(http.MethodPost, "/api/v1/issues", "Bearer "+tokFull, invisibleProj, func(r *http.Request) {
		r.Header.Set("Idempotency-Key", "k-404")
	}); w.Code != http.StatusNotFound {
		t.Fatalf("invisible project: got %d body=%s", w.Code, w.Body.String())
	}
	outOfScopeProj := fmt.Sprintf(`{"project":{"id":%q},"category":{"id":%q},"summary":"x","description":"d"}`, p2, catEnabled)
	if w := f.native(http.MethodPost, "/api/v1/issues", "Bearer "+tokFull, outOfScopeProj, func(r *http.Request) {
		r.Header.Set("Idempotency-Key", "k-403")
	}); w.Code != http.StatusForbidden || !strings.Contains(w.Header().Get("WWW-Authenticate"), `insufficient_scope`) {
		t.Fatalf("out-of-scope project: got %d hdr=%q body=%s", w.Code, w.Header().Get("WWW-Authenticate"), w.Body.String())
	}

	var count int
	if err := f.admin.QueryRow(ctx, `SELECT count(*) FROM issues WHERE project_id=$1::uuid`, p1).Scan(&count); err != nil || count != 2 {
		t.Fatalf("expected 2 issues in DB, got %d err=%v", count, err)
	}
}

func TestNativeIssueReadETagAndUniformNotFound(t *testing.T) {
	f := openTokenFixture(t)
	attachEpic966Fixture(t, f)
	ctx := context.Background()

	const (
		catP1        = "c2000000-0000-4000-8000-000000000001"
		issuePub     = "d2000000-0000-4000-8000-000000000001"
		issuePriv    = "d2000000-0000-4000-8000-000000000002"
		issueInP3    = "d2000000-0000-4000-8000-000000000003"
		issueInP2    = "d2000000-0000-4000-8000-000000000004"
		issueMissing = "d2000000-0000-4000-8000-000000000099"
	)
	seedCategory(t, f, p1, catP1, "General", true)
	seedCategory(t, f, p2, "c2000000-0000-4000-8000-000000000002", "General", true)
	seedCategory(t, f, p3, "c2000000-0000-4000-8000-000000000003", "General", true)

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			($1::uuid, $2::uuid, $3::uuid, $4, 'Public read', 'Desc', '', '', 'new', 'open', 'public')`, []any{issuePub, p1, catP1, ownerID}},
		{`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			($1::uuid, $2::uuid, $3::uuid, $4, 'Private other', 'Desc', '', '', 'new', 'open', 'private')`, []any{issuePriv, p1, catP1, otherID}},
		{`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			($1::uuid, $2::uuid, $3::uuid, $4, 'P3 issue', 'Desc', '', '', 'new', 'open', 'public')`, []any{issueInP3, p3, "c2000000-0000-4000-8000-000000000003", otherID}},
		{`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			($1::uuid, $2::uuid, $3::uuid, $4, 'P2 issue', 'Desc', '', '', 'new', 'open', 'public')`, []any{issueInP2, p2, "c2000000-0000-4000-8000-000000000002", ownerID}},
	} {
		if _, err := f.admin.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed issues: %v", err)
		}
	}

	tokP1Read := issueTestToken(t, f, ownerID, []string{p1}, []string{"issue-read"})

	// 1. GET -> 200 + ETag = SHA-256(body); HEAD -> same headers, empty body.
	g := f.bearer(http.MethodGet, "/api/v1/issues/"+issuePub, tokP1Read, "")
	if g.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", g.Code, g.Body.String())
	}
	sum := sha256.Sum256(g.Body.Bytes())
	wantETag := `"` + hex.EncodeToString(sum[:]) + `"`
	if g.Header().Get("ETag") != wantETag {
		t.Fatalf("ETag mismatch: got %q want %q", g.Header().Get("ETag"), wantETag)
	}
	h := f.bearer(http.MethodHead, "/api/v1/issues/"+issuePub, tokP1Read, "")
	if h.Code != http.StatusOK || h.Header().Get("ETag") != wantETag || h.Body.Len() != 0 {
		t.Fatalf("HEAD mismatch: code=%d etag=%q len=%d", h.Code, h.Header().Get("ETag"), h.Body.Len())
	}

	// 2. If-None-Match strong, weak, list, * -> 304 without body.
	for _, inm := range []string{wantETag, "W/" + wantETag, `"other", W/` + wantETag, "*"} {
		c := f.native(http.MethodGet, "/api/v1/issues/"+issuePub, "Bearer "+tokP1Read, "", func(r *http.Request) {
			r.Header.Set("If-None-Match", inm)
		})
		if c.Code != http.StatusNotModified || c.Body.Len() != 0 {
			t.Fatalf("If-None-Match %q: code=%d len=%d", inm, c.Code, c.Body.Len())
		}
	}

	// 3. Issue changes -> old ETag returns 200 with new ETag.
	if _, err := f.admin.Exec(ctx, `UPDATE issues SET summary='Updated summary' WHERE id=$1::uuid`, issuePub); err != nil {
		t.Fatalf("update issue: %v", err)
	}
	g2 := f.native(http.MethodGet, "/api/v1/issues/"+issuePub, "Bearer "+tokP1Read, "", func(r *http.Request) {
		r.Header.Set("If-None-Match", wantETag)
	})
	if g2.Code != http.StatusOK || g2.Header().Get("ETag") == wantETag {
		t.Fatalf("after update: code=%d etag=%q", g2.Code, g2.Header().Get("ETag"))
	}

	// 4. Out-of-scope visible project -> 403 insufficient_scope without ETag.
	denied := f.bearer(http.MethodGet, "/api/v1/issues/"+issueInP2, tokP1Read, "")
	if denied.Code != http.StatusForbidden || denied.Header().Get("ETag") != "" || !strings.Contains(denied.Header().Get("WWW-Authenticate"), "insufficient_scope") {
		t.Fatalf("out-of-scope issue: code=%d etag=%q auth=%q", denied.Code, denied.Header().Get("ETag"), denied.Header().Get("WWW-Authenticate"))
	}

	// 5. Missing, private, invisible P3 -> identical 404 not_found without ETag even with If-None-Match: *.
	for _, id := range []string{issueMissing, issuePriv, issueInP3} {
		nf := f.native(http.MethodGet, "/api/v1/issues/"+id, "Bearer "+tokP1Read, "", func(r *http.Request) {
			r.Header.Set("If-None-Match", "*")
		})
		if nf.Code != http.StatusNotFound || nf.Header().Get("ETag") != "" {
			t.Fatalf("expected 404 without ETag for %s, got %d etag=%q", id, nf.Code, nf.Header().Get("ETag"))
		}
	}
}

func TestNativeFilterListAndSearchRoutes(t *testing.T) {
	f := openTokenFixture(t)
	attachEpic966Fixture(t, f)
	ctx := context.Background()

	const (
		catP1      = "c3000000-0000-4000-8000-000000000001"
		filterGlob = "f3000000-0000-4000-8000-000000000001"
		filterPriv = "f3000000-0000-4000-8000-000000000002"
		issue1     = "e3000000-0000-4000-8000-000000000001"
		issue2     = "e3000000-0000-4000-8000-000000000002"
	)
	seedCategory(t, f, p1, catP1, "General", true)
	defBytes, _ := json.Marshal(reporting.FilterConfig{Location: time.UTC}.Defaults(false))

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO project_actor_roles (actor_id, role_level) VALUES ($1, 25), ($2, 25) ON CONFLICT (actor_id) DO UPDATE SET role_level=25`, []any{ownerID, otherID}},
		{`UPDATE project_members SET role_level=25 WHERE project_id=$1::uuid`, []any{p1}},
		{`INSERT INTO workspace_named_filters (id, owner_id, scope, name, is_public, filter) VALUES
			($1::uuid, $3, '', 'Global Public', true, $4::jsonb),
			($2::uuid, $3, $5, 'Other Private', false, $4::jsonb)`, []any{filterGlob, filterPriv, otherID, string(defBytes), p1}},
		{`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			($1::uuid, $3::uuid, $4::uuid, $5, 'One', 'd', '', '', 'new', 'open', 'public'),
			($2::uuid, $3::uuid, $4::uuid, $5, 'Two', 'd', '', '', 'new', 'open', 'public')`, []any{issue1, issue2, p1, catP1, ownerID}},
	} {
		if _, err := f.admin.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed filter fixtures: %v", err)
		}
	}

	tokP1Read := issueTestToken(t, f, ownerID, []string{p1}, []string{"issue-read"})

	// List filters -> 200 with Global Public only.
	lw := f.bearer(http.MethodGet, "/api/v1/projects/"+p1+"/filters", tokP1Read, "")
	if lw.Code != http.StatusOK {
		t.Fatalf("list filters status=%d body=%s", lw.Code, lw.Body.String())
	}
	var listBody struct {
		Items []app.IntegrationNamedFilter `json:"items"`
	}
	_ = json.Unmarshal(lw.Body.Bytes(), &listBody)
	if len(listBody.Items) != 1 || listBody.Items[0].ID != filterGlob {
		t.Fatalf("unexpected filter list: %+v", listBody.Items)
	}

	// Search with per_page=1 -> page 1 has issue1 + links.next; page 2 has issue2; page 3 empty.
	s1 := f.bearer(http.MethodGet, "/api/v1/projects/"+p1+"/filters/"+filterGlob+"/issues?per_page=1", tokP1Read, "")
	if s1.Code != http.StatusOK {
		t.Fatalf("search p1 status=%d body=%s", s1.Code, s1.Body.String())
	}
	var p1Body struct {
		Items []app.IntegrationIssueSummary `json:"items"`
		Links struct {
			Next string `json:"next"`
		} `json:"links"`
	}
	_ = json.Unmarshal(s1.Body.Bytes(), &p1Body)
	if len(p1Body.Items) != 1 || p1Body.Items[0].ID != issue1 || p1Body.Links.Next == "" {
		t.Fatalf("unexpected search page 1: %s", s1.Body.String())
	}
	s2 := f.bearer(http.MethodGet, p1Body.Links.Next, tokP1Read, "")
	if s2.Code != http.StatusOK {
		t.Fatalf("search p2 status=%d", s2.Code)
	}
	var p2Body struct {
		Items []app.IntegrationIssueSummary `json:"items"`
		Links struct {
			Next string `json:"next"`
		} `json:"links"`
	}
	_ = json.Unmarshal(s2.Body.Bytes(), &p2Body)
	if len(p2Body.Items) != 1 || p2Body.Items[0].ID != issue2 || p2Body.Links.Next != "" {
		t.Fatalf("unexpected search page 2: %s", s2.Body.String())
	}

	// Foreign private filter -> 404.
	if w := f.bearer(http.MethodGet, "/api/v1/projects/"+p1+"/filters/"+filterPriv+"/issues", tokP1Read, ""); w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for foreign private filter, got %d", w.Code)
	}
	// Out-of-scope project -> 403.
	if w := f.bearer(http.MethodGet, "/api/v1/projects/"+p2+"/filters", tokP1Read, ""); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for out-of-scope project, got %d", w.Code)
	}
}

var _ = httptest.NewRequest
