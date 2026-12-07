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

const noteCreateIssue = "402a653f-6881-527c-82f6-a4cb3d977bf7"
const noteCreateOtherIssue = "b72cd0b3-0b6e-5f04-a51d-a0d69206e115"

type recordingNoteCreate struct {
	actor  string
	drafts []issues.NoteDraft
	err    error
}

func (r *recordingNoteCreate) CreateNote(_ context.Context, actor string, draft issues.NoteDraft) (issues.NoteCreation, error) {
	r.actor = actor
	r.drafts = append(r.drafts, draft)
	if r.err != nil {
		return issues.NoteCreation{}, r.err
	}
	return issues.NoteCreation{ID: "29c8cd96-af88-55cf-bc8e-fd4f9815a062", ProjectID: pilotProject}, nil
}

func TestRehearsalNoteCreateTransport(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	reader := &queueFixture{data: reporting.Queue{Details: &issues.Details{
		ID: noteCreateIssue, Project: issues.IssueProject{ID: pilotProject}, Summary: "Authorized issue",
	}}}
	server.AttachQueue(reader)
	workspace := workspacePath + "?issue=" + noteCreateIssue
	endpoint := issueDetailPath + noteCreateIssue + issueNotesSuffix
	post := func(path, body, session string, change func(*http.Request)) *httptest.ResponseRecorder {
		return visit(server, http.MethodPost, path, body, session, func(r *http.Request) {
			r.RequestURI = path
			if change != nil {
				change(r)
			}
		})
	}
	off := visit(server, http.MethodGet, workspace, "", session, nil)
	if strings.Contains(off.Body.String(), "note-create-form") {
		t.Fatal("composer visible with transport disabled")
	}
	expectResponse(t, post(endpoint, "", session, nil), http.StatusNotFound, "")

	writer := &recordingNoteCreate{}
	if err := server.AttachRehearsalNoteCreate(writer); err != nil {
		t.Fatal(err)
	}
	page := visit(server, http.MethodGet, workspace, "", session, nil)
	expectResponse(t, page, http.StatusOK, "")
	for _, expected := range []string{
		`id="note-create-form"`, `action="` + endpoint + `"`, `name="body"`,
		`name="visibility"`, `value="public" selected`, `value="private"`,
	} {
		expectWorkspaceText(t, page.Body.String(), expected)
	}
	form := url.Values{"body": {" synthetic note "}, "visibility": {"private"}}
	for _, name := range []string{"form_token", "submission_key"} {
		field := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
		if len(field) != 2 {
			t.Fatalf("missing signed form field %s", name)
		}
		form.Set(name, html.UnescapeString(field[1]))
	}
	otherSession, accepted, err := server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatal("could not initialize second fixture session")
	}
	alternate := issueDetailPath + noteCreateOtherIssue + issueNotesSuffix
	reportForm, _ := getReportForm(t, server, session)
	reportProof := url.Values{
		"body": {"synthetic note"}, "visibility": {"public"},
		"form_token": {reportForm.Get("form_token")}, "submission_key": {reportForm.Get("submission_key")},
	}
	actor, _ := server.sessions.Actor(session)
	anotherForm, err := server.noteCreate.form(actor, session, noteCreateIssue)
	if err != nil {
		t.Fatal(err)
	}
	mismatchedProof := url.Values{
		"body": {"synthetic note"}, "visibility": {"public"},
		"form_token": {form.Get("form_token")}, "submission_key": {anotherForm.SubmissionKey},
	}
	guarded := []struct {
		name, path, session, raw string
		change                   func(*http.Request)
		status                   int
		code                     string
	}{
		{"signed out", endpoint, "", form.Encode(), nil, 401, "session_required"},
		{"missing origin", endpoint, session, form.Encode(), func(r *http.Request) { r.Header.Del("Origin") }, 403, "invalid_origin"},
		{"duplicate origin", endpoint, session, form.Encode(), func(r *http.Request) { r.Header.Add("Origin", testOrigin) }, 403, "invalid_origin"},
		{"other origin", endpoint, session, form.Encode(), func(r *http.Request) { r.Header.Set("Origin", "https://example.invalid") }, 403, "invalid_origin"},
		{"other session", endpoint, otherSession, form.Encode(), nil, 403, "invalid_form_token"},
		{"other issue", alternate, session, form.Encode(), nil, 403, "invalid_form_token"},
		{"report proof", endpoint, session, reportProof.Encode(), nil, 403, "invalid_form_token"},
		{"mixed note form proofs", endpoint, session, mismatchedProof.Encode(), nil, 403, "invalid_form_token"},
		{"missing token", endpoint, session, "body=note&visibility=public&submission_key=" + url.QueryEscape(form.Get("submission_key")), nil, 403, "invalid_form_token"},
		{"unknown field", endpoint, session, form.Encode() + "&actor=synthetic", nil, 400, "invalid_note_form"},
		{"duplicate body", endpoint, session, form.Encode() + "&body=duplicate", nil, 400, "invalid_note_form"},
		{"query delimiter", endpoint + "?", session, form.Encode(), nil, 400, "invalid_note_form"},
		{"unsupported media", endpoint, session, form.Encode(), func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }, 415, "unsupported_form"},
		{"oversized body", endpoint, session, strings.Repeat("x", maxNoteFormBytes+1), nil, 413, "note_form_too_large"},
	}
	for _, test := range guarded {
		t.Run(test.name, func(t *testing.T) {
			response := post(test.path, test.raw, test.session, test.change)
			expectResponse(t, response, test.status, "")
			expectWorkspaceText(t, response.Body.String(), test.code)
			if len(writer.drafts) != 0 {
				t.Fatal("refusal entered the Issues command")
			}
		})
	}
	location := workspacePath + "?issue=" + noteCreateIssue + "&project=" + pilotProject
	expectResponse(t, post(endpoint, form.Encode(), session, nil), http.StatusSeeOther, location)
	expectResponse(t, post(endpoint, form.Encode(), session, nil), http.StatusSeeOther, location)
	if len(writer.drafts) != 2 || writer.drafts[0] != writer.drafts[1] ||
		writer.drafts[0].IssueID != noteCreateIssue || writer.drafts[0].Body != " synthetic note " ||
		writer.drafts[0].Visibility != "private" || writer.drafts[0].SubmissionKey == "" ||
		writer.actor == "" {
		t.Fatal("transport changed replay or trusted command fields incorrectly")
	}
	for _, refusal := range []struct {
		err    error
		status int
		code   string
	}{
		{issues.ErrIssueUnavailable, 404, "issue_unavailable"},
		{issues.ErrInvalidNote, 422, "invalid_note"},
		{issues.ErrNoteForbidden, 403, "note_forbidden"},
		{issues.ErrNoteReadOnly, 403, "note_read_only"},
		{issues.ErrNoteConflict, 409, "submission_conflict"},
	} {
		writer.err = refusal.err
		response := post(endpoint, form.Encode(), session, nil)
		expectResponse(t, response, refusal.status, "")
		expectWorkspaceText(t, response.Body.String(), refusal.code)
	}
	reader.data.Details = nil
	if strings.Contains(visit(server, http.MethodGet, workspace, "", session, nil).Body.String(), "note-create-form") {
		t.Fatal("composer visible with no authorized Inspector issue")
	}
}
