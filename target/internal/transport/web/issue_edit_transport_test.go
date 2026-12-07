package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

type workspaceIssueEditFixture struct {
	actor string
	draft issues.IssueEditDraft
	calls int
	err   error
}

func (f *workspaceIssueEditFixture) EditIssue(_ context.Context, actor string, draft issues.IssueEditDraft) (issues.IssueEditResult, error) {
	f.actor, f.draft = actor, draft
	f.calls++
	return issues.IssueEditResult{ProjectID: pilotProject, Revision: draft.Revision + 1}, f.err
}

func (f *workspaceIssueEditFixture) ListIssueHandlers(_ context.Context, actor, issueID, query, after string) (issues.IssueHandlerPage, error) {
	if actor != firstActor || issueID != workspaceFixtureID(801) {
		return issues.IssueHandlerPage{}, issues.ErrIssueUnavailable
	}
	if query != "Planner & lead" || after != "following" {
		return issues.IssueHandlerPage{}, issues.ErrInvalidIssueEdit
	}
	return issues.IssueHandlerPage{Candidates: []issues.IssueHandler{{ID: secondActor, Name: "Planner"}}, Next: "more"}, nil
}

// Transport checks for Epic 942 W1 and W2. Durable permission and write proof lives in PostgreSQL tests.
func TestWorkspaceIssuePatchStrictTransport(t *testing.T) {
	srv, session, observer := verifyProjectSessions(t)
	writer := &workspaceIssueEditFixture{}
	if err := srv.AttachIssueEditing(writer); err != nil {
		t.Fatal(err)
	}
	issue := workspaceFixtureID(801)
	path := issueDetailPath + issue
	proof := srv.issueEdit.sign(firstActor, session, issue, 4)
	prefix := fmt.Sprintf(`{"revision":4,"form_token":%q,`, proof)
	for _, tc := range []struct {
		name, target, token, body, origin string
		status                            int
	}{
		{"no session", path, "", prefix + `"summary":"Edited"}`, testOrigin, 401},
		{"wrong origin", path, session, prefix + `"summary":"Edited"}`, "https://different-origin.invalid", 403},
		{"wrong actor", path, observer, prefix + `"summary":"Edited"}`, testOrigin, 403},
		{"wrong issue", issueDetailPath + workspaceFixtureID(802), session, prefix + `"summary":"Edited"}`, testOrigin, 403},
		{"query", path + "?q=x", session, prefix + `"summary":"Edited"}`, testOrigin, 400},
		{"duplicate", path, session, prefix + `"summary":"first","summ\u0061ry":"second"}`, testOrigin, 400},
		{"unknown caller", path, session, prefix + `"summary":"Edited","actor":"claimed"}`, testOrigin, 400},
		{"wrong case", path, session, prefix + `"Summary":"Edited"}`, testOrigin, 400},
		{"trailing document", path, session, prefix + `"summary":"Edited"}{}`, testOrigin, 400},
		{"null summary", path, session, prefix + `"summary":null}`, testOrigin, 400},
		{"null priority", path, session, prefix + `"priority":null}`, testOrigin, 400},
		{"fractional priority", path, session, prefix + `"priority":40.0}`, testOrigin, 400},
		{"orphan high surrogate", path, session, prefix + `"summary":"\ud840"}`, testOrigin, 400},
		{"orphan low surrogate", path, session, prefix + `"summary":"\udc00"}`, testOrigin, 400},
		{"invalid UTF-8", path, session, prefix + `"summary":"` + string([]byte{0xff}) + `"}`, testOrigin, 400},
		{"oversized body", path, session, prefix + `"summary":"` + strings.Repeat("a", maxIssuePatchBytes) + `"}`, testOrigin, 413},
		{"empty summary", path, session, prefix + `"summary":""}`, testOrigin, 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := visit(srv, http.MethodPatch, tc.target, tc.body, tc.token, func(r *http.Request) {
				r.RequestURI = tc.target
				r.Header.Set("Origin", tc.origin)
				r.Header.Set("Content-Type", "application/json")
			})
			expectResponse(t, response, tc.status, "")
			if writer.calls != 0 {
				t.Fatal("an invalid request reached the issue writer")
			}
		})
	}
	valid := prefix + `"summary":"Edited \ud83d\ude03","assignee":null}`
	patch := func() *http.Response {
		return visit(srv, http.MethodPatch, path, valid, session, func(r *http.Request) {
			r.RequestURI = path
			r.Header.Set("Origin", testOrigin)
			r.Header.Set("Content-Type", "application/json; charset=utf-8")
		}).Result()
	}
	response := patch()
	if response.StatusCode != 200 || writer.actor != firstActor || writer.calls != 1 || writer.draft.IssueID != issue ||
		writer.draft.Revision != 4 || writer.draft.Summary == nil || *writer.draft.Summary != "Edited 😃" ||
		writer.draft.Assignee == nil || *writer.draft.Assignee != "" || writer.draft.Description != nil {
		t.Fatalf("valid patch got HTTP %d and draft %+v for actor %q", response.StatusCode, writer.draft, writer.actor)
	}
	writer.err = issues.ErrIssueEditStale
	if response := patch(); response.StatusCode != 409 {
		t.Fatalf("stale patch got HTTP %d", response.StatusCode)
	}
}

func TestWorkspaceIssueEditControlsAndCandidateRoute(t *testing.T) {
	srv, session, observer := verifyProjectSessions(t)
	if err := srv.AttachIssueEditing(&workspaceIssueEditFixture{}); err != nil {
		t.Fatal(err)
	}
	issue := workspaceFixtureID(801)
	controls := &issues.IssueEditControls{Revision: 4, Assignee: firstActor, AssigneeName: "Reporter", CanAssign: true,
		NextCandidate: "following", Candidates: []issues.IssueHandler{{ID: secondActor, Name: `Planner <lead>`}}}
	srv.AttachQueue(&queueFixture{data: reporting.Queue{Details: &issues.Details{ID: issue, Summary: "Fixture issue", Edit: controls}}})
	response := visit(srv, http.MethodGet, workspacePath+"?issue="+issue, "", session, nil)
	expectResponse(t, response, 200, "")
	for _, text := range []string{`id="issue-assignment-form"`, `id="issue-assignee"`, `Planner &lt;lead&gt;`,
		`data-issue-assignee="` + firstActor + `">Reporter`, `data-revision="4"`, `data-next-candidate="following"`} {
		expectWorkspaceText(t, response.Body.String(), text)
	}
	if strings.Contains(response.Body.String(), `id="issue-edit-form"`) {
		t.Fatal("an assignment-only actor saw the field editor")
	}
	controls.CanAssign, controls.CanEdit = false, true
	response = visit(srv, http.MethodGet, workspacePath+"?issue="+issue, "", session, nil)
	expectResponse(t, response, 200, "")
	expectWorkspaceText(t, response.Body.String(), `id="issue-edit-form"`)
	if strings.Contains(response.Body.String(), `id="issue-assignee"`) {
		t.Fatal("an edit-only actor saw the restricted assignment choices")
	}
	handlers := issueDetailPath + issue + "/handlers?q=Planner+%26+lead&after=following"
	for _, tc := range []struct {
		token string
		want  int
	}{{session, 200}, {observer, 404}, {"", 401}} {
		response := visit(srv, http.MethodGet, handlers, "", tc.token, func(r *http.Request) { r.RequestURI = handlers })
		expectResponse(t, response, tc.want, "")
		if (tc.want == 200) != strings.Contains(response.Body.String(), `"next":"more"`) {
			t.Fatalf("unexpected candidate visibility at HTTP %d: %s", tc.want, response.Body.String())
		}
	}
}
