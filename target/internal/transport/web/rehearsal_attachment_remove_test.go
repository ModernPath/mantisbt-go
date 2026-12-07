package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const removableIssueFile = "f303b5f9-821b-58f8-b9e0-c31ac7d3e50c"
const removableNoteFile = "6a0cf604-fdbb-52f5-9145-f5114a4b6513"
const hiddenNoteFile = "09ca8ff8-3b4e-5a5f-9f35-6a7cae4bd8ee"

type recordingAttachmentRemover struct {
	drafts               []issues.AttachmentRemovalDraft
	readErr, mutationErr error
}

func (r *recordingAttachmentRemover) ReadAttachmentRemoval(_ context.Context, _, issue, file string) (issues.AttachmentRemovalState, error) {
	state := issues.AttachmentRemovalState{
		IssueID: issue, ProjectID: pilotProject, AttachmentID: file, Filename: "Fixture <report>.txt",
	}
	if file == removableNoteFile {
		state.NoteID = noteEditNote
		state.NoteVersion = 7
	}
	return state, r.readErr
}

func (r *recordingAttachmentRemover) RemoveAttachment(ctx context.Context, actor string, draft issues.AttachmentRemovalDraft) (issues.AttachmentRemovalState, error) {
	r.drafts = append(r.drafts, draft)
	if r.mutationErr != nil {
		return issues.AttachmentRemovalState{}, r.mutationErr
	}
	return r.ReadAttachmentRemoval(ctx, actor, draft.IssueID, draft.AttachmentID)
}

func TestRehearsalAttachmentRemovalTransport(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	server.AttachQueue(&queueFixture{data: reporting.Queue{
		Details: &issues.Details{ID: noteEditIssue, Project: issues.IssueProject{ID: pilotProject}},
		Conversation: &issues.ImportedConversation{
			Notes: []issues.Note{{ID: noteEditNote, Visibility: "public"}},
			Attachments: []issues.ImportedAttachment{
				{ID: removableIssueFile, Name: "Issue file"},
				{ID: removableNoteFile, Name: "Note file", NoteID: noteEditNote},
				{ID: hiddenNoteFile, Name: "Hidden note file", NoteID: noteEditOtherNote},
			},
		},
	}})
	const workspace = workspacePath + "?issue=" + noteEditIssue
	const issueEndpoint = issueDetailPath + noteEditIssue + "/attachments/" + removableIssueFile + "/delete"
	const noteEndpoint = issueDetailPath + noteEditIssue + "/attachments/" + removableNoteFile + "/delete"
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
	expectResponse(t, request(http.MethodGet, issueEndpoint, "", session, nil), http.StatusNotFound, "")
	if strings.Contains(request(http.MethodGet, workspace, "", session, nil).Body.String(), "data-attachment-remove-link") {
		t.Fatal("remove link shown while transport is off")
	}
	store := &recordingAttachmentRemover{}
	if err := server.AttachRehearsalAttachmentRemoval(store); err != nil {
		t.Fatal(err)
	}
	board := request(http.MethodGet, workspace, "", session, nil).Body.String()
	for _, path := range []string{issueEndpoint, noteEndpoint} {
		expectWorkspaceText(t, board, "data-attachment-remove-link href=\""+path+"\">Remove attachment")
	}
	if strings.Contains(board, hiddenNoteFile) || strings.Contains(board, "Hidden note file") {
		t.Fatal("Inspector exposed an attachment linked to a note outside the projection")
	}
	getForm := func(path, version string) url.Values {
		t.Helper()
		page := request(http.MethodGet, path, "", session, nil)
		expectResponse(t, page, http.StatusOK, "")
		for _, expected := range []string{
			`id="attachment-remove-form"`, `name="version" value="` + version + `"`,
			`name="confirm" value="remove">Remove attachment`, "Fixture &lt;report&gt;.txt",
			`href="` + workspace + `&amp;project=` + pilotProject + `">Cancel`,
		} {
			expectWorkspaceText(t, page.Body.String(), expected)
		}
		if page.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("confirmation form may be cached")
		}
		signed := regexp.MustCompile(`name="form_token" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
		if len(signed) != 2 {
			t.Fatal("confirmation form had no signed token")
		}
		return url.Values{"confirm": {"remove"}, "version": {version}, "form_token": {signed[1]}}
	}
	expectResponse(t, request(http.MethodGet, issueDetailPath+noteEditIssue+"/attachments", "", session, nil), http.StatusNotFound, "")
	expectResponse(t, request(http.MethodGet, strings.TrimSuffix(issueEndpoint, "/delete")+"/content", "", session, nil), http.StatusNotFound, "")
	issueForm := getForm(issueEndpoint, "0")
	noteForm := getForm(noteEndpoint, "7")
	expectResponse(t, request(http.MethodGet, noteEndpoint, "", "", nil), http.StatusUnauthorized, "")
	expectResponse(t, request(http.MethodGet, noteEndpoint+"?", "", session, nil), http.StatusBadRequest, "")
	expectResponse(t, request(http.MethodGet, strings.Replace(noteEndpoint, removableNoteFile, "%36"+removableNoteFile[1:], 1), "", session, nil), http.StatusNotFound, "")
	expectResponse(t, request(http.MethodPatch, noteEndpoint, "", session, nil), http.StatusMethodNotAllowed, "")
	expectResponse(t, request(http.MethodPost, issueEndpoint, noteForm.Encode(), session, nil), http.StatusForbidden, "")
	alternateSession, accepted, err := server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatal("could not initialize second fixture session")
	}
	expectResponse(t, request(http.MethodPost, noteEndpoint, noteForm.Encode(), alternateSession, nil), http.StatusForbidden, "")
	expectResponse(t, request(http.MethodPost, noteEndpoint, noteForm.Encode(), session,
		func(r *http.Request) { r.Header.Del("Origin") }), http.StatusForbidden, "")
	noteForm.Set("confirm", "cancel")
	expectResponse(t, request(http.MethodPost, noteEndpoint, noteForm.Encode(), session, nil), http.StatusUnprocessableEntity, "")
	noteForm.Del("confirm")
	expectResponse(t, request(http.MethodPost, noteEndpoint, noteForm.Encode(), session, nil), http.StatusUnprocessableEntity, "")
	noteForm["confirm"] = []string{"remove", "remove"}
	expectResponse(t, request(http.MethodPost, noteEndpoint, noteForm.Encode(), session, nil), http.StatusUnprocessableEntity, "")
	noteForm.Set("confirm", "remove")
	noteForm.Set("version", "07")
	expectResponse(t, request(http.MethodPost, noteEndpoint, noteForm.Encode(), session, nil), http.StatusBadRequest, "")
	noteForm.Set("version", "8")
	expectResponse(t, request(http.MethodPost, noteEndpoint, noteForm.Encode(), session, nil), http.StatusForbidden, "")
	noteForm.Set("version", "7")
	expectResponse(t, request(http.MethodPost, noteEndpoint, noteForm.Encode()+"&unexpected=value", session, nil), http.StatusBadRequest, "")
	if len(store.drafts) != 0 {
		t.Fatal("confirmation GET or refused request wrote data")
	}
	location := workspace + "&project=" + pilotProject
	expectResponse(t, request(http.MethodPost, issueEndpoint, issueForm.Encode(), session, nil), http.StatusSeeOther, location)
	expectResponse(t, request(http.MethodDelete, noteEndpoint, noteForm.Encode(), session, nil), http.StatusSeeOther, location)
	if store.drafts[0] != (issues.AttachmentRemovalDraft{IssueID: noteEditIssue, AttachmentID: removableIssueFile, ExpectedNoteVersion: 0}) ||
		store.drafts[1] != (issues.AttachmentRemovalDraft{IssueID: noteEditIssue, AttachmentID: removableNoteFile, ExpectedNoteVersion: 7}) {
		t.Fatal("removed attachment or version did not match authorized form")
	}
	for _, item := range []struct {
		err    error
		status int
	}{
		{issues.ErrAttachmentUnavailable, http.StatusNotFound},
		{issues.ErrNoteStale, http.StatusConflict},
		{issues.ErrAttachmentRemovalReadOnly, http.StatusForbidden},
		{issues.ErrAttachmentRemovalForbidden, http.StatusForbidden},
		{issues.ErrInvalidAttachmentRemoval, http.StatusUnprocessableEntity},
	} {
		store.mutationErr = item.err
		expectResponse(t, request(http.MethodPost, noteEndpoint, noteForm.Encode(), session, nil), item.status, "")
	}
	store.readErr = issues.ErrAttachmentUnavailable
	expectResponse(t, request(http.MethodGet, noteEndpoint, "", session, nil), http.StatusNotFound, "")
}
