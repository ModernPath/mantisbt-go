package web

import (
	"bytes"
	"context"
	"errors"
	"mime"
	"net/http"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

const attachmentID = "30190000-0000-4000-8000-000000000033"

type recordingAttachment struct {
	actor      string
	issue      string
	attachment string
	file       issues.AttachmentContent
	err        error
}

func (r *recordingAttachment) ReadAttachmentContent(_ context.Context, actor, issue, attachment string) (issues.AttachmentContent, error) {
	r.actor, r.issue, r.attachment = actor, issue, attachment
	return r.file, r.err
}

func TestRehearsalAttachmentDownload(t *testing.T) {
	server, session, _ := verifyProjectSessions(t)
	path := issueDetailPath + newIssue + "/attachments/" + attachmentID + "/content"
	call := func(method, url, token string) (int, http.Header, []byte) {
		w := visit(server, method, url, "", token, func(r *http.Request) {
			r.RequestURI = url
			r.Header.Set("Range", "bytes=0-0")
		})
		return w.Code, w.Header(), w.Body.Bytes()
	}
	if status, _, _ := call(http.MethodGet, path, session); status != 404 {
		t.Fatalf("disabled download = %d, want 404", status)
	}
	content := []byte{0, 0xD4, 0xFF, '\r', '\n'}
	reader := &recordingAttachment{file: issues.AttachmentContent{
		Name: `C:\private\café;".txt`, MediaType: "TEXT/PLAIN; charset=UTF-8", Bytes: content,
	}}
	server.AttachRehearsalIssueAttachments(reader)
	status, headers, body := call(http.MethodGet, path, "")
	expectIssueResponse(t, status, headers, string(body), 401, "{\"error\":\"session_required\"}\n")
	for _, malformed := range []string{
		issueDetailPath + "%34" + newIssue[1:] + "/attachments/" + attachmentID + "/content",
		issueDetailPath + newIssue + "/attachments/%33" + attachmentID[1:] + "/content",
		issueDetailPath + newIssue + "/attachments/not-a-uuid/content",
	} {
		status, headers, body = call(http.MethodGet, malformed, session)
		expectIssueResponse(t, status, headers, string(body), 404, "{\"error\":\"attachment_unavailable\"}\n")
	}
	for _, method := range []string{http.MethodHead, http.MethodPost} {
		status, headers, _ = call(method, path, session)
		if status != 405 || headers.Get("Allow") != "GET" {
			t.Fatalf("%s download = %d, Allow %q", method, status, headers.Get("Allow"))
		}
	}
	if reader.actor != "" || reader.issue != "" || reader.attachment != "" {
		t.Fatal("unauthorized or invalid request invoked attachment reader")
	}
	status, headers, body = call(http.MethodGet, path, session)
	value, params, err := mime.ParseMediaType(headers.Get("Content-Disposition"))
	if status != 200 || headers.Get("Content-Type") != "text/plain" || headers.Get("Content-Length") != "5" ||
		headers.Get("Cache-Control") != "no-store" || headers.Get("X-Content-Type-Options") != "nosniff" ||
		value != "attachment" || params["filename"] != `café;".txt` || err != nil || !bytes.Equal(body, content) {
		t.Fatalf("attachment download = %d, %v, %x", status, headers, body)
	}
	if reader.actor != firstActor || reader.issue != newIssue || reader.attachment != attachmentID {
		t.Fatalf("reader received actor %q, issue %q, attachment %q", reader.actor, reader.issue, reader.attachment)
	}
	reader.file.Name = "..\r\n"
	reader.file.MediaType = "image/svg+xml"
	status, headers, body = call(http.MethodGet, path, session)
	if status != 200 || headers.Get("Content-Type") != "application/octet-stream" ||
		headers.Get("Content-Disposition") != "attachment; filename=attachment" || !bytes.Equal(body, content) {
		t.Fatalf("fallback download = %d, %v, %x", status, headers, body)
	}
	reader.err = issues.ErrAttachmentUnavailable
	status, headers, body = call(http.MethodGet, path, session)
	expectIssueResponse(t, status, headers, string(body), 404, "{\"error\":\"attachment_unavailable\"}\n")
	reader.err = errors.New("fixture datastore diagnostic")
	status, headers, body = call(http.MethodGet, path, session)
	expectIssueResponse(t, status, headers, string(body), 500, "{\"error\":\"attachment_read_failed\"}\n")
}
