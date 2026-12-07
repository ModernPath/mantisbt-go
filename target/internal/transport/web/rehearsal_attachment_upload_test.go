package web

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"regexp"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

type recordingAttachmentUpload struct {
	drafts            []issues.AttachmentUploadDraft
	readErr, writeErr error
	readOnly          bool
}

func (r *recordingAttachmentUpload) ReadAttachmentUpload(_ context.Context, actor, issue, note string) (issues.AttachmentUploadPolicy, error) {
	return issues.AttachmentUploadPolicy{IssueID: issue, ProjectID: pilotProject, NoteID: note, MaxBytes: 16, MaxFiles: 2, ReadOnly: r.readOnly}, r.readErr
}

func (r *recordingAttachmentUpload) UploadAttachments(_ context.Context, _ string, draft issues.AttachmentUploadDraft) (issues.AttachmentUploadResult, error) {
	r.drafts = append(r.drafts, draft)
	return issues.AttachmentUploadResult{ProjectID: pilotProject, Replayed: len(r.drafts) > 1}, r.writeErr
}

func TestRehearsalAttachmentUploadTransport(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	server.AttachQueue(&queueFixture{data: reporting.Queue{
		Details:      &issues.Details{ID: noteEditIssue, Project: issues.IssueProject{ID: pilotProject}},
		Conversation: &issues.ImportedConversation{Notes: []issues.Note{{ID: noteEditNote, Visibility: "public"}}},
	}})
	const issueEndpoint = issueDetailPath + noteEditIssue + "/attachments"
	const noteEndpoint = issueDetailPath + noteEditIssue + "/notes/" + noteEditNote + "/attachments"
	const issueWorkspace = workspacePath + "?issue=" + noteEditIssue
	get := func(path, token string) *httptest.ResponseRecorder {
		return visit(server, http.MethodGet, path, "", token, func(r *http.Request) { r.RequestURI = path })
	}
	expectResponse(t, get(issueEndpoint, session), http.StatusNotFound, "")
	if strings.Contains(get(issueWorkspace, session).Body.String(), "attachment-upload-link") {
		t.Fatal("upload link visible with fixture flag off")
	}
	store := &recordingAttachmentUpload{}
	if err := server.AttachRehearsalAttachmentUpload(store); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"data-issue-attachment-upload-link href=\"" + issueEndpoint + "\"",
		"data-note-attachment-upload-link href=\"" + noteEndpoint + "\"",
	} {
		expectWorkspaceText(t, get(issueWorkspace, session).Body.String(), expected)
	}
	page := get(noteEndpoint, session)
	expectResponse(t, page, http.StatusOK, "")
	for _, expected := range []string{
		`id="attachment-upload-form"`, `enctype="multipart/form-data"`,
		`data-max-bytes="16"`, `data-max-files="2"`, `name="files" multiple`, "Cancel",
	} {
		expectWorkspaceText(t, page.Body.String(), expected)
	}
	if len(store.drafts) != 0 || page.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("upload form read wrote data or allowed caching")
	}
	proof := map[string]string{}
	for _, name := range []string{"form_token", "submission_key"} {
		field := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
		if len(field) != 2 {
			t.Fatalf("missing signed form field %s", name)
		}
		proof[name] = field[1]
	}
	post := func(path, session, origin, filename, content string, count int, duplicateToken bool) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		for name, value := range proof {
			if err := writer.WriteField(name, value); err != nil {
				t.Fatal(err)
			}
		}
		if duplicateToken {
			if err := writer.WriteField("form_token", proof["form_token"]); err != nil {
				t.Fatal(err)
			}
		}
		for range count {
			part, err := writer.CreatePart(textproto.MIMEHeader{
				"Content-Disposition": {`form-data; name="files"; filename="` + filename + `"`},
				"Content-Type":        {"text/html"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return visit(server, http.MethodPost, path, body.String(), session, func(r *http.Request) {
			r.RequestURI = path
			r.Header.Set("Content-Type", writer.FormDataContentType())
			r.Header.Set("Origin", origin)
		})
	}
	expectResponse(t, get(noteEndpoint, ""), http.StatusUnauthorized, "")
	expectResponse(t, get(noteEndpoint+"?", session), http.StatusBadRequest, "")
	expectResponse(t, get(issueEndpoint+"/"+noteEditNote+"/content", session), http.StatusNotFound, "")
	expectResponse(t, post(noteEndpoint, session, "", "report.txt", "body", 1, false), http.StatusForbidden, "")
	expectResponse(t, post(issueEndpoint, session, testOrigin, "report.txt", "body", 1, false), http.StatusForbidden, "")
	expectResponse(t, post(noteEndpoint, session, testOrigin, "../report.txt", "body", 1, false), http.StatusUnprocessableEntity, "")
	expectResponse(t, post(noteEndpoint, session, testOrigin, `C:\fakepath\report.txt`, "body", 1, false), http.StatusUnprocessableEntity, "")
	expectResponse(t, post(noteEndpoint, session, testOrigin, "report.txt", strings.Repeat("x", 17), 1, false), http.StatusRequestEntityTooLarge, "")
	expectResponse(t, post(noteEndpoint, session, testOrigin, "report.txt", "body", 3, false), http.StatusRequestEntityTooLarge, "")
	expectResponse(t, post(noteEndpoint, session, testOrigin, "report.txt", "body", 1, true), http.StatusForbidden, "")
	if len(store.drafts) != 0 {
		t.Fatal("refused upload reached command")
	}
	for range 2 {
		expectResponse(t, post(noteEndpoint, session, testOrigin, "report.txt", "body", 1, false),
			http.StatusSeeOther, issueWorkspace+"&project="+pilotProject)
	}
	first, second := store.drafts[0], store.drafts[1]
	if first.IssueID != noteEditIssue || first.NoteID != noteEditNote || first.SubmissionKey == "" ||
		first.SubmissionKey != second.SubmissionKey || len(first.Files) != 1 ||
		first.Files[0].Name != "report.txt" || !bytes.Equal(first.Files[0].Content, []byte("body")) {
		t.Fatal("valid upload did not preserve file and replay scope")
	}
	for _, item := range []struct {
		err    error
		status int
	}{
		{issues.ErrAttachmentUploadConflict, http.StatusConflict},
		{issues.ErrAttachmentUploadReadOnly, http.StatusForbidden},
		{issues.ErrAttachmentUnavailable, http.StatusNotFound},
		{issues.ErrInvalidAttachmentUpload, http.StatusUnprocessableEntity},
	} {
		store.writeErr = item.err
		expectResponse(t, post(noteEndpoint, session, testOrigin, "report.txt", "body", 1, false), item.status, "")
	}
	store.readOnly = true
	store.writeErr = nil
	expectResponse(t, get(noteEndpoint, session), http.StatusForbidden, "")
	expectResponse(t, post(noteEndpoint, session, testOrigin, "report.txt", "body", 1, false),
		http.StatusSeeOther, issueWorkspace+"&project="+pilotProject)
	store.writeErr = issues.ErrAttachmentUploadReadOnly
	expectResponse(t, post(noteEndpoint, session, testOrigin, "report.txt", "different", 1, false),
		http.StatusForbidden, "")
	store.readErr = issues.ErrAttachmentUnavailable
	expectResponse(t, get(noteEndpoint, session), http.StatusNotFound, "")
}

func TestRehearsalAttachmentUploadTotalBodyLimit(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("form_token", "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	budget := int64(body.Len() + 10)
	body.Write(make([]byte, 4096))
	request := httptest.NewRequest(http.MethodPost, "/", &body)
	request.ContentLength = -1
	reader := http.MaxBytesReader(httptest.NewRecorder(), request.Body, budget)
	defer reader.Close()
	_, _, err := readAttachmentUploadForm(reader, writer.Boundary(), issues.AttachmentUploadPolicy{MaxBytes: 16, MaxFiles: 2})
	if !errors.Is(err, issues.ErrAttachmentUploadTooLarge) {
		t.Fatalf("got error %v for unknown-length multipart body exceeding total limit", err)
	}
}
