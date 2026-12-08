package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	reportstore "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/internal/reporting"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
	"mantisbtmodern.local/pilot/internal/transport/api"
)

// Epic 966 fixture: categories, roles, issues and named filters on top of
// the Epic 965 token fixture.
const (
	catP1    = "c1000000-0000-4000-8000-0000000000c1"
	catP1Off = "c1000000-0000-4000-8000-0000000000c0"
	catP2    = "c2000000-0000-4000-8000-0000000000c2"
	catP3    = "c3000000-0000-4000-8000-0000000000c3"

	nativeIssues = "/api/v1/issues"
)

type issueFixture struct {
	*tokenFixture
	reporting *issues.Reporting
	reading   *issues.Reading
	search    *reportingpostgres.IntegrationSearchReader
	profiles  app.IssueProfiles
	config    reporting.FilterConfig
}

func openIssueFixture(t *testing.T) *issueFixture {
	t.Helper()
	f := openTokenFixture(t)
	x := &issueFixture{tokenFixture: f}
	// The runtime grants for issue reporting.
	f.exec(t, "GRANT INSERT ON "+f.schema+".issues, "+f.schema+".issue_history, "+f.schema+".issue_submission_receipts TO "+f.role)
	f.exec(t, "GRANT USAGE ON ALL SEQUENCES IN SCHEMA "+f.schema+" TO "+f.role)
	f.exec(t, "UPDATE "+f.schema+".projects SET initial_status='new', initial_resolution='open', initial_visibility='public'")
	f.exec(t, `INSERT INTO `+f.schema+`.project_categories (id, project_id, name, enabled) VALUES
		('`+catP1+`', '`+p1+`', 'General', true), ('`+catP1Off+`', '`+p1+`', 'Retired', false),
		('`+catP2+`', '`+p2+`', 'General', true), ('`+catP3+`', '`+p3+`', 'General', true)`)
	f.exec(t, "UPDATE "+f.schema+".project_members SET role_level=55")
	f.exec(t, "INSERT INTO "+f.schema+".project_members (project_id, actor_id, role_level) VALUES ('"+p1+"', '"+otherID+"', 55), ('"+p3+"', '"+otherID+"', 55)")

	reader := projectstore.New(f.pool)
	x.profiles = app.IssueProfiles{Identity: f.sessions}
	issueReader := reportstore.NewIssueReader(f.pool, reader, x.profiles)
	x.reading = issues.NewReading(issueReader)
	x.reporting = issues.NewReporting(app.ReportingProjects{Reader: reader}, reportstore.New(f.pool))
	var provider reportingpostgres.CompatibilityProvider
	x.config, provider = app.PilotCompatibility(20, false)
	x.search = reportingpostgres.NewIntegrationSearch(f.pool, app.QueueAccess(reader, issueReader), provider)
	if err := f.web.AttachReporting(x.reporting); err != nil {
		t.Fatal(err)
	}
	x.remount()
	return x
}

// remount builds the native server with Epic 966's routes, as main does.
func (x *issueFixture) remount() {
	x.mount(api.Options{})
	x.api.AttachIssues(x.reporting, x.reading)
	x.api.AttachFilters(app.NewIntegrationSearch(x.search, x.profiles))
}

func reportBody(project, category, summary string) string {
	body, _ := json.Marshal(map[string]any{
		"project": map[string]string{"id": project}, "category": map[string]string{"id": category},
		"summary": summary, "description": "Steps fail on the integration.", "steps_to_reproduce": "1. Run", "additional_information": "",
	})
	return string(body)
}

// report sends POST /api/v1/issues with an optional Idempotency-Key.
func (x *issueFixture) report(value, key, body string) *httptest.ResponseRecorder {
	return x.native(http.MethodPost, nativeIssues, "Bearer "+value, body, func(r *http.Request) {
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
	})
}

func (x *issueFixture) read(method, issueID, value string, header map[string]string) *httptest.ResponseRecorder {
	return x.native(method, nativeIssues+"/"+issueID, "Bearer "+value, "", func(r *http.Request) {
		for name, v := range header {
			r.Header.Set(name, v)
		}
	})
}

// counts is the number of issues, creation history events and receipts.
func (x *issueFixture) counts(t *testing.T) [3]int {
	t.Helper()
	var c [3]int
	err := x.admin.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM `+x.schema+`.issues),
		(SELECT count(*) FROM `+x.schema+`.issue_history WHERE event_type='issue_created'),
		(SELECT count(*) FROM `+x.schema+`.issue_submission_receipts)`).Scan(&c[0], &c[1], &c[2])
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// seedIssue stores an issue directly with its creation event.
func (x *issueFixture) seedIssue(t *testing.T, project, category, reporter, summary, visibility string) string {
	t.Helper()
	var id string
	err := x.admin.QueryRow(context.Background(), `INSERT INTO `+x.schema+`.issues
		(project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility)
		VALUES ($1,$2,$3,$4,'Seeded description','','','new','open',$5) RETURNING id::text`,
		project, category, reporter, summary, visibility).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	x.exec(t, "INSERT INTO "+x.schema+".issue_history (issue_id, actor_id, event_type) VALUES ($1, $2, 'issue_created')", id, reporter)
	return id
}

// seedFilter stores a named filter with the given saved data.
func (x *issueFixture) seedFilter(t *testing.T, owner, scope, name string, public bool, data any) string {
	t.Helper()
	payload, ok := data.(string)
	if !ok {
		encoded, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		payload = string(encoded)
	}
	var id string
	err := x.admin.QueryRow(context.Background(), `INSERT INTO `+x.schema+`.workspace_named_filters
		(owner_id, scope, name, is_public, filter) VALUES ($1,$2,$3,$4,$5::jsonb) RETURNING id::text`,
		owner, scope, name, public, payload).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (x *issueFixture) defaults() reporting.CompatibilityFilter { return x.config.Defaults(false) }

func etagOf(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func decodeObject(t *testing.T, w *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &object); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return object
}

type filterPage struct {
	Items []struct {
		ID      string `json:"id"`
		Summary string `json:"summary"`
		Status  string `json:"status"`
		Project struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"project"`
	} `json:"items"`
	Page    int               `json:"page"`
	PerPage int               `json:"per_page"`
	Links   map[string]string `json:"links"`
}

func (p filterPage) ids() []string {
	ids := make([]string, len(p.Items))
	for i, item := range p.Items {
		ids[i] = item.ID
	}
	return ids
}

func filterIssuesPath(project, filter, query string) string {
	path := "/api/v1/projects/" + project + "/filters/" + filter + "/issues"
	if query != "" {
		path += "?" + query
	}
	return path
}

func (x *issueFixture) searchPage(t *testing.T, value, project, filter, query string) (*httptest.ResponseRecorder, filterPage) {
	t.Helper()
	w := x.bearer(http.MethodGet, filterIssuesPath(project, filter, query), value, "")
	var page filterPage
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatalf("search body %q: %v", w.Body.String(), err)
		}
	}
	return w, page
}

type listedFilter struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Public bool   `json:"public"`
	Owner  struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	} `json:"owner"`
}

func (x *issueFixture) listFilters(t *testing.T, value, project string) (*httptest.ResponseRecorder, []listedFilter) {
	t.Helper()
	w := x.bearer(http.MethodGet, "/api/v1/projects/"+project+"/filters", value, "")
	var body struct {
		Items []listedFilter `json:"items"`
	}
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("list body %q: %v", w.Body.String(), err)
		}
	}
	return w, body.Items
}

// httpsClient serves the fixture over a real TLS listener for the canonical
// authority (the UR scenarios' HTTPS entry point).
type httpsResponse struct {
	status int
	header http.Header
	body   []byte
}

func (x *issueFixture) httpsClient(t *testing.T) func(method, path, token, body string, header map[string]string) httpsResponse {
	t.Helper()
	var mu sync.Mutex
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		x.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	client := server.Client()
	return func(method, path, token, body string, header map[string]string) httpsResponse {
		t.Helper()
		r, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Host = authority
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		for name, v := range header {
			r.Header.Set(name, v)
		}
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		return httpsResponse{status: response.StatusCode, header: response.Header, body: raw}
	}
}

var (
	formKey   = regexp.MustCompile(`name="submission_key" value="([^"]+)"`)
	formToken = regexp.MustCompile(`name="form_token" value="([^"]+)"`)
)

// browserReport opens the browser report form for the project and submits
// it; it returns the form's submission key text (before its signature).
func (x *issueFixture) browserReport(t *testing.T, session, project, category, summary string) string {
	t.Helper()
	open := x.browser(http.MethodGet, "/workspace/issues/new?project="+project, session, nil, nil)
	expectStatus(t, open, http.StatusOK, "open report form")
	key, token := formKey.FindStringSubmatch(open.Body.String()), formToken.FindStringSubmatch(open.Body.String())
	if key == nil || token == nil {
		t.Fatalf("report form without key or token: %q", open.Body.String())
	}
	submitted := x.browser(http.MethodPost, "/workspace/issues", session, url.Values{
		"project": {project}, "form_token": {token[1]}, "submission_key": {key[1]}, "category": {category},
		"summary": {summary}, "description": {"Steps fail on the integration."}, "steps": {"1. Run"}, "additional": {""},
	}, nil)
	expectStatus(t, submitted, http.StatusSeeOther, "browser report")
	text, _, _ := strings.Cut(key[1], ".")
	return text
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
