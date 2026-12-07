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

type recordingNoteDelete struct {
	readErr, mutationErr error
	drafts               []issues.NoteDeleteDraft
}

func (r *recordingNoteDelete) ReadNoteDelete(_ context.Context, _, issue, note string) (issues.NoteDeleteState, error) {
	if r.readErr != nil {
		return issues.NoteDeleteState{}, r.readErr
	}
	return issues.NoteDeleteState{IssueID: issue, NoteID: note, ProjectID: pilotProject, Version: 7}, nil
}

func (r *recordingNoteDelete) DeleteNote(_ context.Context, _ string, draft issues.NoteDeleteDraft) (issues.NoteDeleteState, error) {
	r.drafts = append(r.drafts, draft)
	if r.mutationErr != nil {
		return issues.NoteDeleteState{}, r.mutationErr
	}
	return issues.NoteDeleteState{IssueID: draft.IssueID, NoteID: draft.NoteID, ProjectID: pilotProject, Version: 8}, nil
}

func TestRehearsalNoteDeleteTransport(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	queue := reporting.Queue{
		Details: &issues.Details{ID: noteEditIssue, Project: issues.IssueProject{ID: pilotProject}, Summary: "Authorized issue"},
		Conversation: &issues.ImportedConversation{
			Notes:     []issues.Note{{ID: noteEditNote, Body: "Current note", Visibility: "private"}},
			Deletions: []issues.ImportedNoteDeletion{{Actor: "Remover <A>", Version: 8}},
		},
	}
	reader := &queueFixture{data: queue}
	server.AttachQueue(reader)
	workspace := workspacePath + "?issue=" + noteEditIssue
	endpoint := issueDetailPath + noteEditIssue + "/notes/" + noteEditNote + "/delete"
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
	expectResponse(t, request(http.MethodGet, endpoint, "", session, nil), http.StatusNotFound, "")
	off := visit(server, http.MethodGet, workspace, "", session, nil).Body.String()
	if strings.Contains(off, "data-note-delete-link") || strings.Contains(off, "data-note-deletion-activity") {
		t.Fatal("removal UI rendered with its adapter disabled")
	}

	editor := &recordingNoteDelete{}
	if err := server.AttachRehearsalNoteDelete(editor); err != nil {
		t.Fatal(err)
	}
	board := visit(server, http.MethodGet, workspace, "", session, nil).Body.String()
	expectWorkspaceText(t, board, `data-note-delete-link href="`+endpoint+`">Remove note`)
	expectWorkspaceText(t, board, `<li data-note-deletion-activity data-note-deletion-version="8">Note removed by Remover &lt;A&gt;</li>`)

	page := request(http.MethodGet, endpoint, "", session, nil)
	expectResponse(t, page, http.StatusOK, "")
	for _, expected := range []string{
		`id="note-delete-form"`, `action="` + endpoint + `"`, `name="version" value="7"`,
		`name="confirm" value="remove">Remove note`, `href="/workspace?issue=` + noteEditIssue + `&amp;project=` + pilotProject + `">Cancel`,
	} {
		expectWorkspaceText(t, page.Body.String(), expected)
	}
	if len(editor.drafts) != 0 || strings.Contains(page.Body.String(), "Current note") {
		t.Fatal("confirmation GET mutated or disclosed unnecessary note content")
	}
	match := regexp.MustCompile(`name="form_token" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
	if len(match) != 2 {
		t.Fatal("removal form did not render a signed token")
	}
	form := url.Values{"confirm": {"remove"}, "version": {"7"}, "form_token": {html.UnescapeString(match[1])}}
	otherSession, accepted, err := server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatal("could not initialize second fixture session")
	}
	missingConfirm := url.Values{"version": form["version"], "form_token": form["form_token"]}
	altered := url.Values{"confirm": form["confirm"], "form_token": form["form_token"], "version": {"8"}}
	if err := server.AttachRehearsalNoteEdit(&recordingNoteEdit{}); err != nil {
		t.Fatal(err)
	}
	actor, _ := server.sessions.Actor(session)
	editProof := url.Values{"confirm": form["confirm"], "version": form["version"],
		"form_token": {server.noteEdit.sign(actor, session, noteEditIssue, noteEditNote, 7)}}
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
		{"no confirmation", endpoint, session, missingConfirm.Encode(), nil, 422, "confirmation_required"},
		{"wrong confirmation", endpoint, session, missingConfirm.Encode() + "&confirm=cancel", nil, 422, "confirmation_required"},
		{"duplicate confirmation", endpoint, session, form.Encode() + "&confirm=remove", nil, 400, "invalid_note_form"},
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
	expectResponse(t, request(http.MethodDelete, endpoint, form.Encode(), session, nil), http.StatusSeeOther, location)
	want := issues.NoteDeleteDraft{IssueID: noteEditIssue, NoteID: noteEditNote, ExpectedVersion: 7}
	if len(editor.drafts) != 2 || editor.drafts[0] != want || editor.drafts[1] != want {
		t.Fatalf("transport changed the checked removal draft: %v", editor.drafts)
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
	editor.mutationErr = issues.ErrIssueUnavailable
	expectResponse(t, request(http.MethodPost, endpoint, form.Encode(), session, nil), http.StatusNotFound, "")
	reader.data.Conversation.Notes = nil
	removedBoard := visit(server, http.MethodGet, workspace, "", session, nil).Body.String()
	expectWorkspaceText(t, removedBoard, "Note removed by Remover &lt;A&gt;")
	for _, hidden := range []string{noteEditNote, "Current note", "data-note-delete-link"} {
		if strings.Contains(removedBoard, hidden) {
			t.Fatalf("removed note leaked via %q", hidden)
		}
	}
	editor.readErr = issues.ErrIssueUnavailable
	hidden := request(http.MethodGet, endpoint, "", session, nil)
	expectResponse(t, hidden, 404, "")
	if strings.Contains(hidden.Body.String(), "note-delete-form") {
		t.Fatal("hidden note response exposed a removal form")
	}
}
