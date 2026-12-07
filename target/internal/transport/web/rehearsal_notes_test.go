package web

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

type recordingIssueNotes struct {
	actor string
	issue string
	err   error
}

func (r *recordingIssueNotes) ReadIssueNotes(_ context.Context, actor, issue string) ([]issues.Note, error) {
	r.actor, r.issue = actor, issue
	return []issues.Note{}, r.err
}

func TestRehearsalIssueNotesTransport(t *testing.T) {
	server, session, _ := verifyProjectSessions(t)
	path := issueDetailPath + newIssue + "/notes"
	status, _, _ := getIssueResponse(server, newIssue+"/notes", session)
	if status != http.StatusNotFound {
		t.Fatalf("disabled rehearsal status = %d, want 404", status)
	}

	reader := &recordingIssueNotes{}
	server.AttachRehearsalIssueNotes(reader)
	status, headers, body := getIssueResponse(server, "invalid/notes", "")
	expectIssueResponse(t, status, headers, body, 401, "{\"error\":\"session_required\"}\n")
	status, headers, body = getIssueResponse(server, "invalid/notes", session)
	expectIssueResponse(t, status, headers, body, 404, "{\"error\":\"issue_unavailable\"}\n")
	status, headers, body = getIssueResponse(server, "%34"+newIssue[1:]+"/notes", session)
	expectIssueResponse(t, status, headers, body, 404, "{\"error\":\"issue_unavailable\"}\n")
	unsupported := visit(server, http.MethodPost, path, "", session, func(r *http.Request) { r.RequestURI = path })
	if unsupported.Code != 405 || unsupported.Header().Get("Allow") != "GET" {
		t.Fatalf("POST notes = %d, Allow %q", unsupported.Code, unsupported.Header().Get("Allow"))
	}
	if reader.actor != "" || reader.issue != "" {
		t.Fatalf("invalid or unauthorized request invoked reader")
	}
	status, headers, body = getIssueResponse(server, newIssue+"/notes", session)
	expectIssueResponse(t, status, headers, body, 200, "{\"notes\":[]}\n")
	if reader.actor != firstActor || reader.issue != newIssue {
		t.Fatalf("reader received actor %q and issue %q", reader.actor, reader.issue)
	}
	reader.err = issues.ErrIssueUnavailable
	status, headers, body = getIssueResponse(server, newIssue+"/notes", session)
	expectIssueResponse(t, status, headers, body, 404, "{\"error\":\"issue_unavailable\"}\n")
	reader.err = errors.New("fixture datastore diagnostic")
	status, headers, body = getIssueResponse(server, newIssue+"/notes", session)
	expectIssueResponse(t, status, headers, body, 500, "{\"error\":\"issue_read_failed\"}\n")
}
