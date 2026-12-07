package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const noteEditIssue = "402a653f-6881-527c-82f6-a4cb3d977bf7"
const noteEditNote = "29c8cd96-af88-55cf-bc8e-fd4f9815a062"
const noteEditOtherNote = "39be5e1c-1d52-5e6a-a252-11e1b8a38144"

type recordingNoteEdit struct {
	readErr, editErr error
	drafts           []issues.NoteEditDraft
}

func (r *recordingNoteEdit) ReadNoteEdit(_ context.Context, _, issue, note string) (issues.NoteEditState, error) {
	if r.readErr != nil {
		return issues.NoteEditState{}, r.readErr
	}
	return issues.NoteEditState{IssueID: issue, NoteID: note, ProjectID: pilotProject,
		Version: 7, Body: "Before <b>edit</b>"}, nil
}

func (r *recordingNoteEdit) EditNote(_ context.Context, _ string, draft issues.NoteEditDraft) (issues.NoteEditState, error) {
	r.drafts = append(r.drafts, draft)
	if r.editErr != nil {
		return issues.NoteEditState{}, r.editErr
	}
	return issues.NoteEditState{IssueID: draft.IssueID, NoteID: draft.NoteID, ProjectID: pilotProject, Version: 7}, nil
}

func TestRehearsalNoteEditTransport(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	queue := reporting.Queue{
		Details:      &issues.Details{ID: noteEditIssue, Project: issues.IssueProject{ID: pilotProject}, Summary: "Authorized issue"},
		Conversation: &issues.ImportedConversation{Notes: []issues.Note{{ID: noteEditNote, Body: "Before edit"}}},
	}
	server.AttachQueue(&queueFixture{data: queue})
	workspace := workspacePath + "?issue=" + noteEditIssue
	endpoint := issueDetailPath + noteEditIssue + "/notes/" + noteEditNote + "/body"
	request := func(method, path, body, session string, change func(*http.Request)) *httptest.ResponseRecorder {
		return visit(server, method, path, body, session, func(r *http.Request) {
			r.RequestURI = path
			if method == http.MethodPatch {
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.Header.Set("Origin", testOrigin)
			}
			if change != nil {
				change(r)
			}
		})
	}
	expectResponse(t, request(http.MethodGet, endpoint, "", session, nil), http.StatusNotFound, "")
	if strings.Contains(visit(server, http.MethodGet, workspace, "", session, nil).Body.String(), "data-note-edit-link") {
		t.Fatal("edit link visible with edit transport disabled")
	}

	editor := &recordingNoteEdit{}
	if err := server.AttachRehearsalNoteEdit(editor); err != nil {
		t.Fatal(err)
	}
	workspaceHTML := visit(server, http.MethodGet, workspace, "", session, nil).Body.String()
	expectWorkspaceText(t, workspaceHTML, `data-note-edit-link href="`+endpoint+`">Edit note`)
	page := request(http.MethodGet, endpoint, "", session, nil)
	expectResponse(t, page, http.StatusOK, "")
	for _, expected := range []string{
		`id="note-edit-form"`, `action="` + endpoint + `"`, `name="body"`,
		`Before &lt;b&gt;edit&lt;/b&gt;`, `name="version" value="7"`,
	} {
		expectWorkspaceText(t, page.Body.String(), expected)
	}
	match := regexp.MustCompile(`name="form_token" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
	if len(match) != 2 {
		t.Fatal("editor did not render a signed form token")
	}
	form := url.Values{"body": {"Updated note"}, "version": {"7"}, "form_token": {html.UnescapeString(match[1])}}
	reportForm, _ := getReportForm(t, server, session)
	reportProof := url.Values{"body": form["body"], "version": form["version"], "form_token": reportForm["form_token"]}
	unsupported := request(http.MethodDelete, endpoint, "", session, nil)
	expectResponse(t, unsupported, http.StatusMethodNotAllowed, "")
	if unsupported.Header().Get("Allow") != "GET, POST, PATCH" {
		t.Fatal("note edit route did not advertise its methods")
	}
	noncanonical := strings.Replace(endpoint, noteEditNote, "%32"+noteEditNote[1:], 1)
	expectResponse(t, request(http.MethodGet, noncanonical, "", session, nil), http.StatusNotFound, "")
	otherSession, accepted, err := server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatal("could not initialize second fixture session")
	}
	tampered := url.Values{"body": form["body"], "form_token": form["form_token"], "version": {"8"}}
	guarded := []struct {
		name, path, session, raw string
		change                   func(*http.Request)
		status                   int
		code                     string
	}{
		{"signed out", endpoint, "", form.Encode(), nil, 401, "session_required"},
		{"missing origin", endpoint, session, form.Encode(), func(r *http.Request) { r.Header.Del("Origin") }, 403, "invalid_origin"},
		{"duplicate origin", endpoint, session, form.Encode(), func(r *http.Request) { r.Header.Add("Origin", testOrigin) }, 403, "invalid_origin"},
		{"other session", endpoint, otherSession, form.Encode(), nil, 403, "invalid_form_token"},
		{"other note", strings.Replace(endpoint, noteEditNote, noteEditOtherNote, 1), session, form.Encode(), nil, 403, "invalid_form_token"},
		{"other issue", strings.Replace(endpoint, noteEditIssue, noteCreateOtherIssue, 1), session, form.Encode(), nil, 403, "invalid_form_token"},
		{"other version", endpoint, session, tampered.Encode(), nil, 403, "invalid_form_token"},
		{"report proof", endpoint, session, reportProof.Encode(), nil, 403, "invalid_form_token"},
		{"zero version", endpoint, session, "body=note&version=0", nil, 400, "invalid_note_form"},
		{"missing token", endpoint, session, "body=note&version=7", nil, 403, "invalid_form_token"},
		{"duplicate body", endpoint, session, form.Encode() + "&body=duplicate", nil, 400, "invalid_note_form"},
		{"query delimiter", endpoint + "?", session, form.Encode(), nil, 400, "invalid_note_form"},
		{"unsupported media", endpoint, session, form.Encode(), func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }, 415, "unsupported_form"},
	}
	for _, test := range guarded {
		t.Run(test.name, func(t *testing.T) {
			response := request(http.MethodPost, test.path, test.raw, test.session, test.change)
			expectResponse(t, response, test.status, "")
			expectWorkspaceText(t, response.Body.String(), test.code)
			if len(editor.drafts) != 0 {
				t.Fatal("refusal entered the Issues command")
			}
		})
	}
	location := workspacePath + "?issue=" + noteEditIssue + "&project=" + pilotProject
	expectResponse(t, request(http.MethodPost, endpoint, form.Encode(), session, nil), http.StatusSeeOther, location)
	expectResponse(t, request(http.MethodPatch, endpoint, form.Encode(), session, nil), http.StatusSeeOther, location)
	want := issues.NoteEditDraft{IssueID: noteEditIssue, NoteID: noteEditNote, Body: "Updated note", ExpectedVersion: 7}
	if len(editor.drafts) != 2 || editor.drafts[0] != want || editor.drafts[1] != want {
		t.Fatalf("transport did not preserve the checked draft: %v", editor.drafts)
	}
	for _, denial := range []struct {
		err    error
		status int
		code   string
	}{
		{issues.ErrIssueUnavailable, 404, "issue_unavailable"},
		{issues.ErrInvalidNote, 422, "invalid_note"},
		{issues.ErrNoteForbidden, 403, "note_forbidden"},
		{issues.ErrNoteReadOnly, 403, "note_read_only"},
		{issues.ErrNoteStale, 409, "note_stale"},
	} {
		editor.editErr = denial.err
		response := request(http.MethodPost, endpoint, form.Encode(), session, nil)
		expectResponse(t, response, denial.status, "")
		expectWorkspaceText(t, response.Body.String(), denial.code)
	}
	editor.readErr = issues.ErrIssueUnavailable
	hidden := request(http.MethodGet, endpoint, "", session, nil)
	expectResponse(t, hidden, 404, "")
	if strings.Contains(hidden.Body.String(), "note-edit-form") {
		t.Fatal("hidden note response exposed an editor")
	}
	editor.readErr = issues.ErrNoteForbidden
	expectResponse(t, request(http.MethodGet, endpoint, "", session, nil), 403, "")
}
