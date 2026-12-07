package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

func TestIssueRelationshipRouteRequiresVerifiedSession(t *testing.T) {
	server, _, _ := verifyProjectSessions(t)
	send := issueLifecycleHTTPS(t, server)
	for _, suffix := range []struct{ method, path string }{
		{http.MethodPost, "/relationships"},
		{http.MethodGet, "/relationships/" + workspaceFixtureID(902) + "/confirmation"},
		{http.MethodDelete, "/relationships/" + workspaceFixtureID(902)},
	} {
		code, _, body := send(suffix.method, issueDetailPath+workspaceFixtureID(901)+suffix.path, "", "", nil)
		if code != http.StatusUnauthorized || !strings.Contains(body, `"session_required"`) {
			t.Errorf("%s %s got %d %q, want a verified session", suffix.method, suffix.path, code, body)
		}
	}
}

type relationshipTestCall struct {
	actor, issue, target string
	kind                 int
	version              int64
}

type relationshipTestWriter struct {
	put, remove chan relationshipTestCall
	detail      issues.Relationship
	visibleEdge string
	stale       int64
}

func (f *relationshipTestWriter) PutIssueRelationship(_ context.Context, actor, issue, sibling string, kind int) error {
	f.put <- relationshipTestCall{actor: actor, issue: issue, target: sibling, kind: kind}
	return nil
}

func (f *relationshipTestWriter) ReadIssueRelationshipRemoval(_ context.Context, _, issue, edge string) (issues.Relationship, error) {
	if edge != f.visibleEdge || issue != workspaceFixtureID(901) {
		return issues.Relationship{}, issues.ErrIssueUnavailable
	}
	return f.detail, nil
}

func (f *relationshipTestWriter) RemoveIssueRelationship(_ context.Context, actor, issue, edge string, version int64) error {
	f.remove <- relationshipTestCall{actor: actor, issue: issue, target: edge, version: version}
	if version == f.stale {
		return issues.ErrRelationshipStale
	}
	if edge != f.visibleEdge || issue != workspaceFixtureID(901) {
		return issues.ErrIssueUnavailable
	}
	return nil
}

// Epic 944 R2 transport passes only authenticated input and
// the edge version from a fresh signed confirmation to the guarded writer.
func TestIssueRelationshipHTTPSProofs(t *testing.T) {
	server, session, observer := verifyProjectSessions(t)
	issue, sibling, edge := workspaceFixtureID(901), workspaceFixtureID(902), workspaceFixtureID(903)
	putPath := issueRelationshipPath(issue)
	removePath := putPath + "/" + edge
	writer := &relationshipTestWriter{
		put: make(chan relationshipTestCall, 10), remove: make(chan relationshipTestCall, 10), visibleEdge: edge, stale: 6,
		detail: issues.Relationship{ID: edge, SiblingID: sibling, SiblingSummary: "Fixture sibling", Kind: issues.RelationshipChildOf, Version: 7},
	}
	if err := server.AttachIssueRelationships(writer); err != nil {
		t.Fatal(err)
	}
	handler := server.issueRelationships
	now := time.Date(2026, 12, 7, 18, 30, 0, 0, time.UTC)
	handler.now = func() time.Time { return now }
	send := issueLifecycleHTTPS(t, server)
	headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"}}
	headers.Set(relationshipProofHeader, handler.sign(firstActor, session, "put", putPath, ""))
	put := `{"sibling_id":"` + sibling + `"}`
	check := func(method, path, session, body string, headers http.Header, status int, errorCode string) string {
		t.Helper()
		if headers == nil {
			headers = make(http.Header)
		}
		actual, responseHeaders, payload := send(method, path, session, body, headers)
		if actual != status || responseHeaders.Get("Cache-Control") != "no-store" ||
			(errorCode != "" && !strings.Contains(payload, `"`+errorCode+`"`)) {
			t.Fatalf("%s %s got %d %q, want %d %s with no-store", method, path, actual, payload, status, errorCode)
		}
		return payload
	}
	modified := func(original http.Header, key, value string) http.Header {
		result := original.Clone()
		result.Set(key, value)
		return result
	}
	check(http.MethodGet, putPath, session, "", headers, 405, "")
	check(http.MethodPost, putPath+"?", session, put, headers, 400, "invalid_relationship")
	check(http.MethodPost, putPath, observer, put, headers, 403, "invalid_form_token")
	check(http.MethodPost, issueRelationshipPath(sibling), session, put, headers, 403, "invalid_form_token")
	check(http.MethodPost, putPath, session, put, modified(headers, "Origin", "https://different.test"), 403, "invalid_origin")
	check(http.MethodPost, putPath, session, put, modified(headers, "Content-Type", "text/plain"), 415, "invalid_relationship")
	check(http.MethodPost, putPath, session, strings.Repeat(" ", maxRelationshipRequestBytes+1), headers, 413, "invalid_relationship")
	check(http.MethodPost, putPath, session, strings.Replace(put, sibling, issue, 1), headers, 404, "relationship_unavailable")
	check(http.MethodPost, putPath, session, put, headers, 204, "")
	check(http.MethodPost, putPath, session, `{"sibling_id":"`+sibling+`","kind":2}`, headers, 204, "")
	for _, kind := range []int{issues.RelationshipRelated, issues.RelationshipParentOf} {
		if len(writer.put) == 0 {
			t.Fatal("expected a dispatched relationship write")
		}
		if call := <-writer.put; call != (relationshipTestCall{actor: firstActor, issue: issue, target: sibling, kind: kind}) {
			t.Fatalf("unexpected relationship write %+v", call)
		}
	}
	if len(writer.put) != 0 {
		t.Fatal("refused input reached the ordinary put writer")
	}

	var confirmation struct{ Proof, Kind string }
	payload := check(http.MethodGet, removePath+"/confirmation", session, "", nil, 200, "")
	if err := json.Unmarshal([]byte(payload), &confirmation); err != nil || confirmation.Kind != "Child of" ||
		confirmation.Proof == "" || !strings.Contains(payload, "Fixture sibling") {
		t.Fatalf("confirmation payload got %q (%v)", payload, err)
	}
	wrongParent := issueRelationshipPath(sibling) + "/" + edge
	for _, target := range []string{wrongParent, putPath + "/" + workspaceFixtureID(904)} {
		if body := check(http.MethodGet, target+"/confirmation", session, "", nil, 404, "relationship_unavailable"); strings.Contains(body, "Fixture sibling") {
			t.Fatalf("unavailable confirmation exposed sibling metadata: %s", body)
		}
	}
	removeHeaders := modified(headers, relationshipProofHeader, confirmation.Proof)
	check(http.MethodDelete, removePath, observer, "", removeHeaders, 403, "invalid_form_token")
	check(http.MethodDelete, wrongParent, session, "", removeHeaders, 403, "invalid_form_token")
	check(http.MethodDelete, removePath, session, `{}`, removeHeaders, 400, "invalid_relationship")
	check(http.MethodDelete, removePath, session, "", modified(removeHeaders, relationshipProofHeader,
		strings.Replace(confirmation.Proof, "7.", "8.", 1)), 403, "invalid_form_token")
	expired := "7." + "1"
	expiredProof := expired + "." + handler.sign(firstActor, session, "remove", removePath, expired)
	check(http.MethodDelete, removePath, session, "", modified(removeHeaders, relationshipProofHeader, expiredProof), 403, "invalid_form_token")
	check(http.MethodDelete, removePath, session, "", modified(removeHeaders, relationshipProofHeader,
		handler.removalProof(firstActor, session, removePath, 6)), 409, "relationship_confirmation_stale")
	check(http.MethodDelete, removePath, session, "", removeHeaders, 204, "")
	for _, version := range []int64{6, 7} {
		if len(writer.remove) == 0 {
			t.Fatal("expected a dispatched relationship removal")
		}
		if call := <-writer.remove; call != (relationshipTestCall{actor: firstActor, issue: issue, target: edge, version: version}) {
			t.Fatalf("unexpected relationship removal %+v", call)
		}
	}
	if len(writer.remove) != 0 {
		t.Fatal("refused proof reached the remove writer")
	}
}

func TestIssueRelationshipStrictDraft(t *testing.T) {
	field := `"sibling_id":"` + workspaceFixtureID(902) + `"`
	for _, body := range []string{
		`null`, `{}`, `[]`, `{"kind":1}`, `{` + field + `,"kind":null}`, `{` + field + `,"kind":1e0}`,
		`{` + field + `,"kind":"1"}`, `{` + field + `,"kind":0}`, `{` + field + `,"kind":4}`,
		`{` + field + `,"actor":"override"}`, `{` + field + `,"kind":2,"k\u0069nd":3}`, `{` + field + `,` + field + `}`,
		`{` + field + `} {}`, `{"sibling_id":"bad"}`, `{"Sibling_id":"bad"}`,
	} {
		if _, _, status := decodeRelationshipDraft([]byte(body)); status != http.StatusBadRequest {
			t.Errorf("unexpectedly accepted draft %s: %d", body, status)
		}
	}
	for _, body := range []string{`{` + field + `}`, `{` + field + `,"kind":3}`} {
		if first, _, status := decodeRelationshipDraft([]byte(body)); status != 0 || first != workspaceFixtureID(902) {
			t.Errorf("rejected valid draft %s", body)
		}
	}
}

func TestIssueRelationshipInspectorReadOnlyRows(t *testing.T) {
	server, session, _ := verifyProjectSessions(t)
	writer := &relationshipTestWriter{}
	if err := server.AttachIssueRelationships(writer); err != nil {
		t.Fatal(err)
	}
	issue, editableEdge, quarantinedEdge := workspaceFixtureID(901), workspaceFixtureID(903), workspaceFixtureID(904)
	detail := &issues.Details{
		ID: issue, Summary: "Fixture issue", CanManageRelationships: true,
		Relationships: []issues.Relationship{
			{ID: editableEdge, SiblingID: workspaceFixtureID(902), SiblingSummary: `Other <issue>`, Kind: issues.RelationshipParentOf, Version: 7},
			{ID: quarantinedEdge, SiblingID: workspaceFixtureID(905), SiblingSummary: "Read-only issue", Kind: issues.RelationshipChildOf, Version: 1, ReadOnly: true},
		},
	}
	server.AttachQueue(&queueFixture{data: reporting.Queue{Details: detail}})
	path := workspacePath + "?issue=" + issue
	response := visit(server, http.MethodGet, path, "", session, nil)
	expectResponse(t, response, http.StatusOK, "")
	page := response.Body.String()
	for _, expected := range []string{`id="relationships-heading"`, "Parent of", "Child of", "Other &lt;issue&gt;", "Read-only issue",
		`data-relationship-add`, `data-relationship-remove="` + issueRelationshipPath(issue) + "/" + editableEdge + `"`} {
		expectWorkspaceText(t, page, expected)
	}
	if strings.Contains(page, quarantinedEdge) {
		t.Fatal("quarantined edge received a write affordance")
	}
	detail.CanManageRelationships = false
	response = visit(server, http.MethodGet, path, "", session, nil)
	expectResponse(t, response, http.StatusOK, "")
	page = response.Body.String()
	if strings.Contains(page, "<form method=\"post\" action=\""+issueRelationshipPath(issue)) || strings.Contains(page, editableEdge) ||
		!strings.Contains(page, "Other &lt;issue&gt;") {
		t.Fatal("read-only actor received relationship write affordances or lost its readable rows")
	}
}
