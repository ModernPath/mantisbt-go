package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

type recordingNoteRevisions struct {
	err      error
	versions []int64
}

func (r *recordingNoteRevisions) ReadNoteRevisions(_ context.Context, _, issue, note string, selected int64) (issues.NoteRevisionSeries, error) {
	r.versions = append(r.versions, selected)
	if r.err != nil || selected == 999 {
		return issues.NoteRevisionSeries{}, issues.ErrIssueUnavailable
	}
	if selected == 0 {
		selected = 3
	}
	return issues.NoteRevisionSeries{
		IssueID: issue, NoteID: note, ProjectID: pilotProject, SelectedVersion: selected,
		Revisions: []issues.NoteRevision{
			{Version: 3, Editor: "Maintainer <A>", Before: "\nBefore <b>edit</b>\r\nNext line",
				After: "After <script>literal</script>", CreatedAt: time.Unix(1_735_689_700, 0)},
			{Version: 2, Editor: "Reporter", Before: "Original", After: "Before edit",
				CreatedAt: time.Unix(1_735_689_660, 0)},
		},
	}, nil
}

func TestRehearsalNoteRevisionsTransport(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	queue := reporting.Queue{
		Details: &issues.Details{ID: noteEditIssue, Project: issues.IssueProject{ID: pilotProject}, Summary: "Authorized issue"},
		Conversation: &issues.ImportedConversation{
			Notes:           []issues.Note{{ID: noteEditNote, Body: "Current note"}, {ID: noteEditOtherNote, Body: "Unavailable history"}},
			RevisionNoteIDs: []string{noteEditNote, "5fbae394-d482-5b8d-96e7-0e18ea789ea0"},
		},
	}
	server.AttachQueue(&queueFixture{data: queue})
	workspace := workspacePath + "?issue=" + noteEditIssue
	endpoint := issueDetailPath + noteEditIssue + "/notes/" + noteEditNote + "/revisions"
	request := func(method, path, session string) *httptest.ResponseRecorder {
		return visit(server, method, path, "", session, func(r *http.Request) { r.RequestURI = path })
	}
	expectResponse(t, request(http.MethodGet, endpoint, session), http.StatusNotFound, "")
	off := visit(server, http.MethodGet, workspace, "", session, nil).Body.String()
	if strings.Contains(off, "data-note-revisions-link") {
		t.Fatal("revision link rendered with its adapter disabled")
	}

	reader := &recordingNoteRevisions{}
	server.AttachRehearsalNoteRevisions(reader)
	board := visit(server, http.MethodGet, workspace, "", session, nil).Body.String()
	expectWorkspaceText(t, board, `data-note-revisions-link href="`+endpoint+`">View revisions`)
	if strings.Count(board, "data-note-revisions-link") != 1 {
		t.Fatal("Inspector exposed a link outside the eligible note projection")
	}

	expectResponse(t, request(http.MethodGet, endpoint, ""), http.StatusUnauthorized, "")
	method := request(http.MethodPost, endpoint, session)
	expectResponse(t, method, http.StatusMethodNotAllowed, "")
	if method.Header().Get("Allow") != "GET" {
		t.Fatal("revision route accepts a mutation method")
	}
	for _, query := range []string{"?", "?revision=", "?revision=01", "?revision=%33", "?revision=+3", "?revision=-1",
		"?revision=9223372036854775808", "?revision=1&revision=2", "?revision=3&extra=1", "?other=3"} {
		expectResponse(t, request(http.MethodGet, endpoint+query, session), http.StatusBadRequest, "")
	}
	noncanonical := strings.Replace(endpoint, noteEditNote, "%32"+noteEditNote[1:], 1)
	expectResponse(t, request(http.MethodGet, noncanonical, session), http.StatusNotFound, "")
	if len(reader.versions) != 0 {
		t.Fatal("session, routing or selector refusal entered the Issues query")
	}

	latest := request(http.MethodGet, endpoint, session)
	expectResponse(t, latest, http.StatusOK, "")
	if latest.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("protected revision response can be stored")
	}
	before, after := latest.Body.String(), "After &lt;script&gt;literal&lt;/script&gt;"
	for _, expected := range []string{
		`id="note-revisions" data-note-selected-version="3"`, `data-note-revision-version="3" data-note-revision-selected`,
		`data-note-revision-author>Maintainer &lt;A&gt;`, "Before &lt;b&gt;edit&lt;/b&gt;&#13;\nNext line", after,
		`href="` + endpoint + `?revision=2">Revision 2`,
	} {
		expectWorkspaceText(t, before, expected)
	}
	if strings.Contains(before, "<script>literal</script>") ||
		strings.Index(before, `data-note-revision-version="3"`) > strings.Index(before, `data-note-revision-version="2"`) {
		t.Fatal("revision history lost escaping or newest-first order")
	}
	older := request(http.MethodGet, endpoint+"?revision=2", session)
	expectResponse(t, older, http.StatusOK, "")
	expectWorkspaceText(t, older.Body.String(), `data-note-revision-version="2" data-note-revision-selected`)
	if len(reader.versions) != 2 || reader.versions[0] != 0 || reader.versions[1] != 2 {
		t.Fatal("revision route mutated the default or explicit selector")
	}
	expectResponse(t, request(http.MethodGet, endpoint+"?revision=999", session), http.StatusNotFound, "")
	reader.err = issues.ErrIssueUnavailable
	unavailable := request(http.MethodGet, endpoint, session)
	expectResponse(t, unavailable, http.StatusNotFound, "")
	if strings.Contains(unavailable.Body.String(), "note-revision-before") {
		t.Fatal("unavailable note leaked revision material")
	}
}
