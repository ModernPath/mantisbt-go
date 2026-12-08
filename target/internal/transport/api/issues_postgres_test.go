package api_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type createdIssue struct {
	Receipt string `json:"receipt"`
	Issue   *struct {
		ID      string `json:"id"`
		Summary string `json:"summary"`
		Project struct {
			ID string `json:"id"`
		} `json:"project"`
	} `json:"issue"`
}

func decodeCreatedIssue(t *testing.T, raw []byte) createdIssue {
	t.Helper()
	var created createdIssue
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("create body %q: %v", raw, err)
	}
	return created
}

// issueKeys is the native issue projection (SR-392 c:b26f046e).
var issueKeys = []string{"additional_information", "category", "description", "history", "id", "project", "reporter",
	"resolution", "status", "steps_to_reproduce", "summary", "visibility"}

// TestCase 7ef1bda7-bfb5-4f38-96f4-4df1b01b72fb
func TestNativeIssueCreateFlow(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "integration", []string{p1}, allOperations, nil)
	send := x.httpsClient(t)
	key := map[string]string{"Idempotency-Key": "retry-key-1"}
	body := reportBody(p1, catP1, "Integration report")
	// UR-320 c:1ce7ad92 the first post returns 201 with a receipt, the issue and Location.
	first := send(http.MethodPost, nativeIssues, value, body, key)
	created := decodeCreatedIssue(t, first.body)
	if first.status != http.StatusCreated || created.Receipt == "" || created.Issue == nil ||
		first.header.Get("Location") != nativeIssues+"/"+created.Issue.ID || created.Issue.Summary != "Integration report" {
		t.Fatalf("first post %d %v %q", first.status, first.header, first.body)
	}
	// UR-320 c:1ce7ad92 the retry with K returns 201 with the same receipt and issue.
	second := send(http.MethodPost, nativeIssues, value, body, key)
	again := decodeCreatedIssue(t, second.body)
	if second.status != http.StatusCreated || again.Receipt != created.Receipt || again.Issue == nil || again.Issue.ID != created.Issue.ID {
		t.Fatalf("retry %d %q; want the same receipt and issue as %q", second.status, second.body, first.body)
	}
	// UR-320 c:1ce7ad92 a different summary with K returns 409 conflict.
	third := send(http.MethodPost, nativeIssues, value, reportBody(p1, catP1, "Another summary"), key)
	if third.status != http.StatusConflict || codeOf(t, string(third.body)) != "conflict" {
		t.Fatalf("different report %d %q; want 409 conflict", third.status, third.body)
	}
	// UR-320 c:1ce7ad92 PostgreSQL holds one issue, one creation history event and one receipt.
	if got := x.counts(t); got != [3]int{1, 1, 1} {
		t.Fatalf("issues, creation events, receipts = %v; want 1, 1, 1", got)
	}
}

// TestCase 1bd9542d-3889-405d-bd1a-b6e746e5d5bb
func TestNativeIssueCreateReceipt(t *testing.T) {
	x := openIssueFixture(t)
	both, _ := x.seed(t, ownerID, "report and read", []string{p1}, allOperations, nil)
	reportOnly, _ := x.seed(t, ownerID, "report only", []string{p1, p2}, []string{"issue-report"}, nil)
	// SR-388 c:ebd6b525 with issue-read on the project: 201 {"receipt","issue"} and Location.
	w := x.report(both, "receipt-both", reportBody(p1, catP1, "Readable report"))
	expectStatus(t, w, http.StatusCreated, "report and read")
	if keys := jsonKeys(t, w.Body.Bytes()); !slices.Equal(keys, []string{"issue", "receipt"}) {
		t.Fatalf("create keys %v; want issue, receipt", keys)
	}
	created := decodeCreatedIssue(t, w.Body.Bytes())
	var issueBody map[string]json.RawMessage
	_ = json.Unmarshal(decodeObject(t, w)["issue"], &issueBody)
	if keys := slices.Sorted(maps.Keys(issueBody)); !slices.Equal(keys, issueKeys) {
		t.Fatalf("created issue keys %v; want %v", keys, issueKeys)
	}
	if created.Issue.Project.ID != p1 || w.Header().Get("Location") != nativeIssues+"/"+created.Issue.ID {
		t.Fatalf("created issue %q Location %q", w.Body.String(), w.Header().Get("Location"))
	}
	var stored string
	if err := x.admin.QueryRow(t.Context(), "SELECT id::text FROM "+x.schema+".issues WHERE summary='Readable report'").Scan(&stored); err != nil || stored != created.Issue.ID {
		t.Fatalf("stored issue %q; response %q", stored, created.Issue.ID)
	}
	// SR-388 c:ebd6b525 a token scoped to issue-report alone: the receipt alone, no Location.
	for _, project := range []string{p1, p2} {
		category := catP1
		if project == p2 {
			category = catP2
		}
		w = x.report(reportOnly, "receipt-only-"+project, reportBody(project, category, "Report-only "+project))
		expectStatus(t, w, http.StatusCreated, "report only")
		if keys := jsonKeys(t, w.Body.Bytes()); !slices.Equal(keys, []string{"receipt"}) || w.Header().Get("Location") != "" {
			t.Fatalf("report-only create %q Location %q; want the receipt alone", w.Body.String(), w.Header().Get("Location"))
		}
		var id string
		if err := x.admin.QueryRow(t.Context(), "SELECT id::text FROM "+x.schema+".issues WHERE summary=$1", "Report-only "+project).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if receipt := decodeCreatedIssue(t, w.Body.Bytes()).Receipt; receipt == "" || strings.Contains(receipt, id) {
			t.Fatalf("receipt %q reveals the issue %q", receipt, id)
		}
	}
}

// TestCase 2ba5fa89-7577-412b-8698-e0adf745c840
func TestNativeIssueCreateIdempotency(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "integration", []string{p1}, allOperations, nil)
	body := reportBody(p1, catP1, "Retry-safe report")
	first := decodeCreatedIssue(t, x.report(value, "same-key", body).Body.Bytes())
	before := x.counts(t)
	// SR-388 c:908a2b9e an equivalent retry returns the same receipt and adds no issue, history or receipt row.
	w := x.report(value, "same-key", body)
	expectStatus(t, w, http.StatusCreated, "retry")
	if again := decodeCreatedIssue(t, w.Body.Bytes()); again.Receipt != first.Receipt || again.Issue.ID != first.Issue.ID {
		t.Fatalf("retry %q differs from %+v", w.Body.String(), first)
	}
	if got := x.counts(t); got != before {
		t.Fatalf("retry wrote rows: %v -> %v", before, got)
	}
	// SR-388 c:908a2b9e a different report with the same key returns 409 conflict with no write.
	expectEnvelope(t, x.report(value, "same-key", reportBody(p1, catP1, "Changed report")), http.StatusConflict, "conflict", nil, "changed report")
	if got := x.counts(t); got != before {
		t.Fatalf("conflict wrote rows: %v -> %v", before, got)
	}
	// SR-388 c:908a2b9e the same key text used through the browser form creates a separate issue.
	session := x.signIn(t, "owner")
	browserKey := x.browserReport(t, session, p1, catP1, "Browser report")
	afterBrowser := x.counts(t)
	w = x.report(value, browserKey, reportBody(p1, catP1, "Browser report"))
	expectStatus(t, w, http.StatusCreated, "native with the browser key")
	if got := x.counts(t); got != [3]int{afterBrowser[0] + 1, afterBrowser[1] + 1, afterBrowser[2] + 1} {
		t.Fatalf("native report with the browser key text: %v -> %v; want a separate issue", afterBrowser, got)
	}
	// EC-3: a history-write failure leaves no issue and no receipt.
	x.exec(t, "REVOKE INSERT ON "+x.schema+".issue_history FROM "+x.role)
	before = x.counts(t)
	expectEnvelope(t, x.report(value, "history-fails", reportBody(p1, catP1, "History fails")), http.StatusServiceUnavailable, "unavailable", nil, "history failure")
	if got := x.counts(t); got != before {
		t.Fatalf("a failed history write left rows: %v -> %v", before, got)
	}
}

// TestCase 2b639a34-333c-4632-9eda-dbc3a62a788b
func TestNativeIssueCreateRefusals(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "integration", []string{p1, p2}, allOperations, nil)
	narrow, _ := x.seed(t, ownerID, "p1 only", []string{p1}, allOperations, nil)
	readOnly, _ := x.seed(t, ownerID, "read only", []string{p1}, []string{"issue-read"}, nil)
	before := x.counts(t)
	// SR-388 c:eb64bcc4 a missing Idempotency-Key, malformed JSON or a body over 16384 bytes: 400 validation_failed.
	expectEnvelope(t, x.report(value, "", reportBody(p1, catP1, "No key")), http.StatusBadRequest, "validation_failed", nil, "missing key")
	expectEnvelope(t, x.report(value, "bad\x7fkey", reportBody(p1, catP1, "Bad key")), http.StatusBadRequest, "validation_failed", nil, "invalid key")
	expectEnvelope(t, x.report(value, strings.Repeat("k", 129), reportBody(p1, catP1, "Long key")), http.StatusBadRequest, "validation_failed", nil, "key over 128")
	expectEnvelope(t, x.report(value, "k1", `{"project":`), http.StatusBadRequest, "validation_failed", nil, "malformed JSON")
	expectEnvelope(t, x.report(value, "k2", `{"project":{"id":"`+p1+`"},"unknown":1}`), http.StatusBadRequest, "validation_failed", nil, "unknown field")
	expectEnvelope(t, x.report(value, "k3", reportBody(p1, catP1, strings.Repeat("s", 16400))), http.StatusBadRequest, "validation_failed", nil, "body over 16384")
	// SR-388 c:eb64bcc4 a field error: 422 validation_failed with fields.
	expectEnvelope(t, x.report(value, "k4", reportBody(p1, catP1, strings.Repeat("s", 129))), http.StatusUnprocessableEntity, "validation_failed", []string{"summary"}, "summary over 128")
	expectEnvelope(t, x.report(value, "k5", reportBody(p1, catP1, "line\nbreak")), http.StatusUnprocessableEntity, "validation_failed", []string{"summary"}, "summary line break")
	expectEnvelope(t, x.report(value, "k6", reportBody(p1, catP1Off, "Disabled category")), http.StatusUnprocessableEntity, "validation_failed", []string{"category"}, "disabled category")
	// SR-388 c:eb64bcc4 a project the owner cannot see: 404 not_found; a visible project outside the scope: 403 insufficient_scope.
	expectEnvelope(t, x.report(value, "k7", reportBody(p3, catP3, "Invisible project")), http.StatusNotFound, "not_found", nil, "invisible project")
	for label, token := range map[string]string{"project outside scope": narrow, "token without issue-report": readOnly} {
		project, category := p2, catP2
		if token == readOnly {
			project, category = p1, catP1
		}
		w := x.report(token, "k8", reportBody(project, category, "Outside scope"))
		expectEnvelope(t, w, http.StatusForbidden, "insufficient_scope", nil, label)
		expectInsufficientScope(t, w, label)
	}
	// SR-388 c:eb64bcc4 each refusal writes no row.
	if got := x.counts(t); got != before {
		t.Fatalf("a refused report wrote rows: %v -> %v", before, got)
	}
}

// TestCase 2302af4b-a3a2-4967-91fa-74fd3e148bdb
func TestNativeIssueReadFlow(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "reader", []string{p1}, []string{"issue-read"}, nil)
	issue := x.seedIssue(t, p1, catP1, ownerID, "Readable issue", "public")
	hidden := x.seedIssue(t, p1, catP1, otherID, "Private to another", "private")
	send := x.httpsClient(t)
	// UR-323 c:cd9648b5 the first read returns 200 with the issue and an ETag.
	first := send(http.MethodGet, nativeIssues+"/"+issue, value, "", nil)
	etag := first.header.Get("ETag")
	if first.status != http.StatusOK || etag == "" || !strings.Contains(string(first.body), `"Readable issue"`) {
		t.Fatalf("read %d ETag %q %q", first.status, etag, first.body)
	}
	// UR-323 c:cd9648b5 If-None-Match of the returned ETag returns 304 with no body.
	second := send(http.MethodGet, nativeIssues+"/"+issue, value, "", map[string]string{"If-None-Match": etag})
	if second.status != http.StatusNotModified || len(second.body) != 0 {
		t.Fatalf("conditional read %d %q; want 304 without body", second.status, second.body)
	}
	// UR-323 c:cd9648b5 an issue it cannot see returns 404 not_found identical to a nonexistent ID.
	unseen := send(http.MethodGet, nativeIssues+"/"+hidden, value, "", nil)
	missing := send(http.MethodGet, nativeIssues+"/f0000000-0000-4000-8000-00000000000f", value, "", nil)
	if unseen.status != http.StatusNotFound || codeOf(t, string(unseen.body)) != "not_found" ||
		string(unseen.body) != string(missing.body) || missing.status != http.StatusNotFound {
		t.Fatalf("unseen %d %q; missing %d %q", unseen.status, unseen.body, missing.status, missing.body)
	}
}

// TestCase aad5bd2e-397a-4001-a4d0-f119c3eb4ccd
func TestNativeIssueReadETag(t *testing.T) {
	x := openIssueFixture(t)
	owner, _ := x.seed(t, ownerID, "owner reader", []string{p1}, []string{"issue-read"}, nil)
	other, _ := x.seed(t, otherID, "other reader", []string{p1}, []string{"issue-read"}, nil)
	issue := x.seedIssue(t, p1, catP1, otherID, "Shared issue", "public")
	// SR-392 c:b26f046e 200 with the issue projection and ETag equal to the quoted SHA-256 hex of the body bytes.
	w := x.read(http.MethodGet, issue, owner, nil)
	expectStatus(t, w, http.StatusOK, "read")
	if keys := jsonKeys(t, w.Body.Bytes()); !slices.Equal(keys, issueKeys) {
		t.Fatalf("issue keys %v; want %v", keys, issueKeys)
	}
	var projection struct {
		ID       string `json:"id"`
		Project  struct{ ID, Name string }
		Category string `json:"category"`
		Reporter string `json:"reporter"`
		Summary  string `json:"summary"`
		History  []struct {
			Type, Actor string
		} `json:"history"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &projection); err != nil {
		t.Fatal(err)
	}
	if projection.ID != issue || projection.Project.ID != p1 || projection.Project.Name != "Alpha" || projection.Category != "General" ||
		projection.Reporter != "other" || projection.Summary != "Shared issue" || len(projection.History) != 1 || projection.History[0].Type != "issue_created" {
		t.Fatalf("projection %q", w.Body.String())
	}
	if got := w.Header().Get("ETag"); got != etagOf(w.Body.Bytes()) {
		t.Fatalf("ETag %q; want %q", got, etagOf(w.Body.Bytes()))
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type %q", w.Header().Get("Content-Type"))
	}
	// SR-392 c:b26f046e two actors reading the same projection get the same ETag.
	theirs := x.read(http.MethodGet, issue, other, nil)
	if theirs.Body.String() != w.Body.String() || theirs.Header().Get("ETag") != w.Header().Get("ETag") {
		t.Fatalf("second actor ETag %q; want %q", theirs.Header().Get("ETag"), w.Header().Get("ETag"))
	}
	// SR-392 c:b26f046e HEAD returns the same headers without a body.
	head := x.read(http.MethodHead, issue, owner, nil)
	expectStatus(t, head, http.StatusOK, "HEAD")
	if head.Body.Len() != 0 {
		t.Fatalf("HEAD body %q", head.Body.String())
	}
	for _, name := range []string{"ETag", "Content-Type", "X-Content-Type-Options", "Cache-Control", "X-Mantis-Version", "Content-Length"} {
		if head.Header().Get(name) != w.Header().Get(name) {
			t.Fatalf("HEAD %s %q; GET %q", name, head.Header().Get(name), w.Header().Get(name))
		}
	}
}

// TestCase abc0b978-aae3-4dfa-b510-0b3ee89434eb
func TestNativeIssueReadConditional(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "reader", []string{p1}, []string{"issue-read"}, nil)
	issue := x.seedIssue(t, p1, catP1, ownerID, "Conditional issue", "public")
	etag := x.read(http.MethodGet, issue, value, nil).Header().Get("ETag")
	// SR-392 c:98fad6ce a matching validator (strong, weak, list or *) returns 304 without body.
	for label, validator := range map[string]string{
		"strong": etag, "weak": "W/" + etag, "list": `"other", ` + etag + `, "more"`, "star": "*",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := x.read(method, issue, value, map[string]string{"If-None-Match": validator})
			if w.Code != http.StatusNotModified || w.Body.Len() != 0 || w.Header().Get("ETag") != etag {
				t.Fatalf("%s %s: %d ETag %q %q; want 304 without body", label, method, w.Code, w.Header().Get("ETag"), w.Body.String())
			}
		}
	}
	if w := x.read(http.MethodGet, issue, value, map[string]string{"If-None-Match": `"stale"`}); w.Code != http.StatusOK {
		t.Fatalf("non-matching validator %d", w.Code)
	}
	// SR-392 c:98fad6ce after the issue changes the old validator returns 200 with a new ETag.
	x.exec(t, "UPDATE "+x.schema+".issues SET summary='Changed summary' WHERE id='"+issue+"'")
	w := x.read(http.MethodGet, issue, value, map[string]string{"If-None-Match": etag})
	if w.Code != http.StatusOK || w.Header().Get("ETag") == etag || w.Header().Get("ETag") != etagOf(w.Body.Bytes()) ||
		!strings.Contains(w.Body.String(), "Changed summary") {
		t.Fatalf("after change %d ETag %q (old %q)", w.Code, w.Header().Get("ETag"), etag)
	}
}

// comparable404 is a 404 response's status, body and headers apart from X-Request-Id.
func comparable404(w *httptest.ResponseRecorder) string {
	header := w.Header().Clone()
	header.Del("X-Request-Id")
	encoded, _ := json.Marshal(header)
	return w.Body.String() + "|" + string(encoded)
}

// TestCase 6323dfbf-54a8-493b-bdf8-400d9196b0bc
func TestNativeIssueReadUniformNotFound(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "reader", []string{p1, p3}, allOperations, nil)
	p1Only, _ := x.seed(t, ownerID, "p1 reader", []string{p1}, []string{"issue-read"}, nil)
	reportOnly, _ := x.seed(t, ownerID, "report only", []string{p1, p2}, []string{"issue-report"}, nil)
	readable := x.seedIssue(t, p1, catP1, ownerID, "Readable", "public")
	private := x.seedIssue(t, p1, catP1, otherID, "Private to other", "private")
	invisibleProject := x.seedIssue(t, p3, catP3, otherID, "Project hidden", "public")
	inP2 := x.seedIssue(t, p2, catP2, ownerID, "In P2", "public")
	// Positive control: the owner reads a readable issue.
	expectStatus(t, x.read(http.MethodGet, readable, value, nil), http.StatusOK, "readable issue")
	// SR-392 c:63a47946 missing, private-unreadable and invisible-project issues get the same 404, with no ETag, also for If-None-Match *.
	reference := x.read(http.MethodGet, "f0000000-0000-4000-8000-00000000000f", value, nil)
	expectEnvelope(t, reference, http.StatusNotFound, "not_found", nil, "missing issue")
	check := func(label, issue string) {
		t.Helper()
		for _, header := range []map[string]string{nil, {"If-None-Match": "*"}} {
			w := x.read(http.MethodGet, issue, value, header)
			expectEnvelope(t, w, http.StatusNotFound, "not_found", nil, label)
			if w.Header().Get("ETag") != "" || comparable404(w) != comparable404(reference) {
				t.Fatalf("%s: 404 %q differs from the missing issue's %q", label, comparable404(w), comparable404(reference))
			}
		}
	}
	check("not an ID", "nope")
	check("private issue of another actor", private)
	check("issue in a project the owner cannot see", invisibleProject)
	// SR-392 c:63a47946 a readable issue in a project outside the token's projects, or with a token without
	// issue-read: 403 insufficient_scope with WWW-Authenticate and no ETag.
	for label, token := range map[string]string{"project outside the token": p1Only, "token without issue-read": reportOnly} {
		issue := inP2
		if token == reportOnly {
			issue = readable
		}
		w := x.read(http.MethodGet, issue, token, map[string]string{"If-None-Match": "*"})
		expectEnvelope(t, w, http.StatusForbidden, "insufficient_scope", nil, label)
		expectInsufficientScope(t, w, label)
		if w.Header().Get("ETag") != "" {
			t.Fatalf("%s: ETag %q on a refusal", label, w.Header().Get("ETag"))
		}
	}
	// SR-392 c:63a47946 after the actor's membership is withdrawn the issue gets the same 404.
	x.exec(t, "DELETE FROM "+x.schema+".project_members WHERE project_id='"+p1+"' AND actor_id='"+ownerID+"'")
	check("after membership withdrawal", readable)
}
