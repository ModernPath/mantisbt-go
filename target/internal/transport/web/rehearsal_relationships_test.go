package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const relationshipIssue = "dcac4fb5-6d3e-5761-abfb-2feee7af38ad"
const relationshipPeer = "0c69b629-1407-5467-95b0-0898565a1ddc"
const relationshipPeerProject = "8d188cfb-437c-52d0-9ed8-da5deeac62b9"
const relationshipFixtureID = "9f1f978b-6869-5814-831d-a3e0f6d2d65f"

type recordingRelationships struct {
	view                 issues.RelationshipView
	saved                []issues.RelationshipDraft
	removed              []issues.RelationshipRemovalDraft
	readErr, mutationErr error
}

func (r *recordingRelationships) ReadRelationshipRemoval(context.Context, string, string, string) (issues.RelationshipView, error) {
	return r.view, r.readErr
}

func (r *recordingRelationships) SaveRelationship(_ context.Context, _ string, draft issues.RelationshipDraft) (issues.RelationshipView, error) {
	r.saved = append(r.saved, draft)
	return r.view, r.mutationErr
}

func (r *recordingRelationships) RemoveRelationship(_ context.Context, _ string, draft issues.RelationshipRemovalDraft) (issues.RelationshipView, error) {
	r.removed = append(r.removed, draft)
	return r.view, r.mutationErr
}

func TestRehearsalRelationshipsTransport(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	row := issues.RelationshipView{
		ID: relationshipFixtureID, IssueID: relationshipIssue, ProjectID: pilotProject,
		PeerIssueID: relationshipPeer, PeerProjectID: relationshipPeerProject, PeerSummary: "Visible <sibling>",
		Kind: issues.RelationshipParentOf, Version: 7,
	}
	kind := issues.RelationshipParentOf
	panel := &issues.RelationshipPanel{
		MayWrite: true, Links: []issues.RelationshipView{row},
		History: []issues.RelationshipActivity{{
			RelationshipID: relationshipFixtureID, PeerIssueID: relationshipPeer, PeerProjectID: relationshipPeerProject,
			PeerSummary: row.PeerSummary, Actor: "Authorized <maintainer>", Action: "add", NextKind: &kind,
			CreatedAt: time.Date(2026, 12, 7, 5, 0, 0, 0, time.UTC),
		}},
	}
	server.AttachQueue(&queueFixture{data: reporting.Queue{
		Details:       &issues.Details{ID: relationshipIssue, Project: issues.IssueProject{ID: pilotProject}},
		Relationships: panel,
	}})
	const workspace = workspacePath + "?issue=" + relationshipIssue
	const collection = issueDetailPath + relationshipIssue + "/relationships"
	const edge = collection + "/" + relationshipFixtureID
	const confirmation = edge + "/delete"
	request := func(method, path, body, session string, change func(*http.Request)) *httptest.ResponseRecorder {
		return visit(server, method, path, body, session, func(r *http.Request) {
			r.RequestURI = path
			if method == http.MethodDelete {
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.Header.Set("Origin", testOrigin)
			}
			if change != nil {
				change(r)
			}
		})
	}
	expectResponse(t, request(http.MethodPost, collection, "", session, nil), http.StatusNotFound, "")
	if strings.Contains(request(http.MethodGet, workspace, "", session, nil).Body.String(), "issue-relationships") {
		t.Fatal("relationship panel shown while adapter is off")
	}
	store := &recordingRelationships{view: row}
	if err := server.AttachRehearsalRelationships(store); err != nil {
		t.Fatal(err)
	}
	board := request(http.MethodGet, workspace, "", session, nil).Body.String()
	for _, expected := range []string{
		`id="issue-relationships"`, `id="issue-relationship-form"`, `action="` + collection + `"`,
		`name="target_issue_id"`, `name="relationship_type"`, `value="1" selected`,
		`data-issue-relationship-id="` + relationshipFixtureID + `"`, "Parent of", "Visible &lt;sibling&gt;",
		`data-related-issue-link href="/workspace?issue=` + relationshipPeer + `&amp;project=` + relationshipPeerProject + `"`,
		`data-relationship-remove-link href="` + confirmation + `"`,
		`id="issue-relationship-history"`, `data-relationship-history-action="add"`, `data-relationship-history-peer`,
		`data-relationship-history-actor>Authorized &lt;maintainer&gt;`, `datetime="2026-12-07T05:00:00Z"`,
	} {
		expectWorkspaceText(t, board, expected)
	}
	panel.MayWrite = false
	readOnly := request(http.MethodGet, workspace, "", session, nil).Body.String()
	if strings.Contains(readOnly, "issue-relationship-form") || strings.Contains(readOnly, "data-relationship-remove-link") ||
		!strings.Contains(readOnly, "data-related-issue-link") {
		t.Fatal("read-only projection did not preserve the link without mutation controls")
	}
	panel.MayWrite = true
	proof := func(body string) string {
		t.Helper()
		found := regexp.MustCompile(`id="(?:issue-relationship|relationship-remove)-form"[^>]*>\s*<input type="hidden" name="form_token" value="([^"]+)"`).FindStringSubmatch(body)
		if len(found) != 2 {
			t.Fatal("form had no scoped proof")
		}
		return found[1]
	}
	add := url.Values{
		"target_issue_id": {relationshipPeer}, "relationship_type": {"2"}, "form_token": {proof(board)},
	}
	page := request(http.MethodGet, confirmation, "", session, nil)
	expectResponse(t, page, http.StatusOK, "")
	for _, expected := range []string{
		`id="relationship-remove-form"`, `action="` + confirmation + `"`, `name="version" value="7"`,
		`name="confirm" value="remove"`, "Visible &lt;sibling&gt;", ">Cancel",
	} {
		expectWorkspaceText(t, page.Body.String(), expected)
	}
	if page.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("confirmation form may be cached")
	}
	remove := url.Values{"form_token": {proof(page.Body.String())}, "version": {"7"}, "confirm": {"remove"}}
	expectResponse(t, request(http.MethodGet, confirmation, "", "", nil), http.StatusUnauthorized, "")
	expectResponse(t, request(http.MethodGet, confirmation+"?", "", session, nil), http.StatusBadRequest, "")
	expectResponse(t, request(http.MethodGet, edge, "", session, nil), http.StatusMethodNotAllowed, "")
	expectResponse(t, request(http.MethodPost, collection, add.Encode(), session, func(r *http.Request) {
		r.Header.Del("Origin")
	}), http.StatusForbidden, "")
	expectResponse(t, request(http.MethodPost, strings.Replace(collection, relationshipIssue, relationshipPeer, 1),
		add.Encode(), session, nil), http.StatusForbidden, "")
	expectResponse(t, request(http.MethodPost, confirmation, remove.Encode(), session, func(r *http.Request) {
		r.Header.Add("Origin", testOrigin)
	}), http.StatusForbidden, "")
	expectResponse(t, request(http.MethodPost, strings.Replace(confirmation, relationshipFixtureID, relationshipPeer, 1),
		remove.Encode(), session, nil), http.StatusForbidden, "")
	remove.Set("form_token", add.Get("form_token"))
	expectResponse(t, request(http.MethodPost, confirmation, remove.Encode(), session, nil), http.StatusForbidden, "")
	remove.Set("form_token", proof(page.Body.String()))
	remove.Del("confirm")
	expectResponse(t, request(http.MethodPost, confirmation, remove.Encode(), session, nil), http.StatusUnprocessableEntity, "")
	remove.Set("confirm", "remove")
	add.Set("relationship_type", "02")
	expectResponse(t, request(http.MethodPost, collection, add.Encode(), session, nil), http.StatusUnprocessableEntity, "")
	add.Set("relationship_type", "2")
	if len(store.saved) != 0 || len(store.removed) != 0 {
		t.Fatal("GET or invalid requests reached relationship mutations")
	}
	location := workspace + "&project=" + pilotProject
	expectResponse(t, request(http.MethodPost, collection, add.Encode(), session, nil), http.StatusSeeOther, location)
	expectResponse(t, request(http.MethodPost, confirmation, remove.Encode(), session, nil), http.StatusSeeOther, location)
	expectResponse(t, request(http.MethodDelete, edge, remove.Encode(), session, nil), http.StatusSeeOther, location)
	if store.saved[0] != (issues.RelationshipDraft{IssueID: relationshipIssue, PeerIssueID: relationshipPeer, Kind: issues.RelationshipParentOf}) ||
		store.removed[0] != (issues.RelationshipRemovalDraft{IssueID: relationshipIssue, RelationshipID: relationshipFixtureID, Version: 7}) {
		t.Fatal("mutation did not preserve verified scope")
	}
	for _, item := range []struct {
		err    error
		status int
	}{
		{issues.ErrRelationshipUnavailable, http.StatusNotFound},
		{issues.ErrRelationshipForbidden, http.StatusForbidden},
		{issues.ErrRelationshipStale, http.StatusConflict},
		{issues.ErrInvalidRelationship, http.StatusUnprocessableEntity},
	} {
		store.mutationErr = item.err
		expectResponse(t, request(http.MethodDelete, edge, remove.Encode(), session, nil), item.status, "")
	}
	store.readErr = issues.ErrRelationshipUnavailable
	hidden := request(http.MethodGet, confirmation, "", session, nil)
	expectResponse(t, hidden, http.StatusNotFound, "")
	if strings.Contains(hidden.Body.String(), row.PeerIssueID) || strings.Contains(hidden.Body.String(), row.PeerSummary) {
		t.Fatal("unavailable confirmation exposed the sibling issue")
	}
}
