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

type recordingNoteVisibility struct {
	readErr, mutationErr error
	drafts               []issues.NoteVisibilityDraft
}

func (r *recordingNoteVisibility) ReadNoteVisibility(_ context.Context, _, issue, note string) (issues.NoteVisibilityState, error) {
	if r.readErr != nil {
		return issues.NoteVisibilityState{}, r.readErr
	}
	return issues.NoteVisibilityState{IssueID: issue, NoteID: note, ProjectID: pilotProject,
		Version: 7, Visibility: "private"}, nil
}

func (r *recordingNoteVisibility) ChangeNoteVisibility(_ context.Context, _ string, draft issues.NoteVisibilityDraft) (issues.NoteVisibilityState, error) {
	r.drafts = append(r.drafts, draft)
	if r.mutationErr != nil {
		return issues.NoteVisibilityState{}, r.mutationErr
	}
	return issues.NoteVisibilityState{IssueID: draft.IssueID, NoteID: draft.NoteID, ProjectID: pilotProject, Version: 7}, nil
}

func TestRehearsalNoteVisibilityTransport(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	queue := reporting.Queue{
		Details: &issues.Details{ID: noteEditIssue, Project: issues.IssueProject{ID: pilotProject}, Summary: "Authorized issue"},
		Conversation: &issues.ImportedConversation{
			Notes: []issues.Note{{ID: noteEditNote, Body: "Current note", Visibility: "private"}},
			VisibilityChanges: []issues.ImportedVisibilityChange{
				{NoteID: noteEditNote, Actor: "Updater <A>", Previous: "public", Visibility: "private", Version: 7},
				{NoteID: noteEditOtherNote, Actor: "Hidden note updater", Previous: "private", Visibility: "public", Version: 2},
			},
		},
	}
	server.AttachQueue(&queueFixture{data: queue})
	workspace := workspacePath + "?issue=" + noteEditIssue
	endpoint := issueDetailPath + noteEditIssue + "/notes/" + noteEditNote + "/visibility"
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
	off := visit(server, http.MethodGet, workspace, "", session, nil).Body.String()
	if strings.Contains(off, "data-note-visibility-link") || strings.Contains(off, "data-note-visibility-activity") {
		t.Fatal("visibility UI rendered with its adapter disabled")
	}

	editor := &recordingNoteVisibility{}
	if err := server.AttachRehearsalNoteVisibility(editor); err != nil {
		t.Fatal(err)
	}
	board := visit(server, http.MethodGet, workspace, "", session, nil).Body.String()
	expectWorkspaceText(t, board, `data-note-visibility-link href="`+endpoint+`">Change visibility`)
	expectWorkspaceText(t, board, `data-note-visibility-activity data-note-visibility-result="private"`)
	expectWorkspaceText(t, board, "Updater &lt;A&gt;")
	if strings.Contains(board, "Hidden note updater") {
		t.Fatal("Inspector exposed an activity row for an undisplayed note")
	}

	page := request(http.MethodGet, endpoint, "", session, nil)
	expectResponse(t, page, http.StatusOK, "")
	for _, expected := range []string{
		`id="note-visibility-form"`, `action="` + endpoint + `"`, `name="visibility"`,
		`value="private" selected`, `name="version" value="7"`,
	} {
		expectWorkspaceText(t, page.Body.String(), expected)
	}
	match := regexp.MustCompile(`name="form_token" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
	if len(match) != 2 {
		t.Fatal("visibility form did not render a signed token")
	}
	form := url.Values{"visibility": {"public"}, "version": {"7"}, "form_token": {html.UnescapeString(match[1])}}
	otherSession, accepted, err := server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatal("could not initialize second fixture session")
	}
	if err := server.AttachRehearsalNoteEdit(&recordingNoteEdit{}); err != nil {
		t.Fatal(err)
	}
	actor, _ := server.sessions.Actor(session)
	editProof := url.Values{"visibility": form["visibility"], "version": form["version"],
		"form_token": {server.noteEdit.sign(actor, session, noteEditIssue, noteEditNote, 7)}}
	altered := url.Values{"visibility": form["visibility"], "form_token": form["form_token"], "version": {"8"}}
	for _, test := range []struct {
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
		{"other version", endpoint, session, altered.Encode(), nil, 403, "invalid_form_token"},
		{"body edit token", endpoint, session, editProof.Encode(), nil, 403, "invalid_form_token"},
		{"duplicate selection", endpoint, session, form.Encode() + "&visibility=private", nil, 400, "invalid_note_form"},
		{"query delimiter", endpoint + "?", session, form.Encode(), nil, 400, "invalid_note_form"},
		{"wrong media", endpoint, session, form.Encode(), func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }, 415, "unsupported_form"},
	} {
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
	want := issues.NoteVisibilityDraft{IssueID: noteEditIssue, NoteID: noteEditNote, Visibility: "public", ExpectedVersion: 7}
	if len(editor.drafts) != 2 || editor.drafts[0] != want || editor.drafts[1] != want {
		t.Fatalf("transport changed the checked visibility draft: %v", editor.drafts)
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
		editor.mutationErr = denial.err
		response := request(http.MethodPost, endpoint, form.Encode(), session, nil)
		expectResponse(t, response, denial.status, "")
		expectWorkspaceText(t, response.Body.String(), denial.code)
	}
	editor.readErr = issues.ErrIssueUnavailable
	hidden := request(http.MethodGet, endpoint, "", session, nil)
	expectResponse(t, hidden, 404, "")
	if strings.Contains(hidden.Body.String(), "note-visibility-form") {
		t.Fatal("hidden note response exposed a visibility form")
	}
}
