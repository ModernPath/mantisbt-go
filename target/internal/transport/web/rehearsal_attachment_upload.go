package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

const (
	attachmentUploadSuffix  = "/attachments"
	maxUploadPayloadBytes   = 64 << 20
	maxUploadParts          = 64
	maxUploadPartOverhead   = 4096
	maxUploadFormFieldBytes = 256
)

type RehearsalAttachmentUploader interface {
	ReadAttachmentUpload(context.Context, string, string, string) (issues.AttachmentUploadPolicy, error)
	UploadAttachments(context.Context, string, issues.AttachmentUploadDraft) (issues.AttachmentUploadResult, error)
}

type attachmentUploadHandler struct {
	service RehearsalAttachmentUploader
	secret  [32]byte
}

type attachmentUploadForm struct {
	Action, Cancel, FormToken, SubmissionKey string
	MaxBytes                                 int64
	MaxFiles                                 int
}

var attachmentUploadTemplate = template.Must(template.New("attachment-upload").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Add attachments · MantisBT</title></head>
<body><main><h1 id="attachment-upload-heading">Add attachments</h1>
<p id="attachment-upload-limits">Maximum {{.MaxFiles}} files, {{.MaxBytes}} bytes per file. Select plain text or PNG files.</p>
<form id="attachment-upload-form" action="{{.Action}}" method="post" enctype="multipart/form-data" aria-labelledby="attachment-upload-heading" data-max-bytes="{{.MaxBytes}}" data-max-files="{{.MaxFiles}}">
<input type="hidden" name="form_token" value="{{.FormToken}}">
<input type="hidden" name="submission_key" value="{{.SubmissionKey}}">
<label for="attachment-upload-files">Files</label>
<input id="attachment-upload-files" type="file" name="files" multiple required accept=".txt,.png" aria-describedby="attachment-upload-limits">
<button type="submit">Upload attachments</button>
<a href="{{.Cancel}}">Cancel</a>
</form></main></body></html>`))

func (s *Server) AttachRehearsalAttachmentUpload(service RehearsalAttachmentUploader) error {
	handler := &attachmentUploadHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.attachmentUpload = handler
	return nil
}

func attachmentUploadPath(issue, note string) string {
	path := issueDetailPath + issue
	if note != "" {
		path += issueNotesSuffix + "/" + note
	}
	return path + attachmentUploadSuffix
}

func attachmentUploadSegments(rawTarget string) (string, string, bool) {
	if issue, note, found := noteMutationSegments(rawTarget, attachmentUploadSuffix); found {
		return issue, note, true
	}
	rawPath, _, _ := strings.Cut(rawTarget, "?")
	prefix, found := strings.CutSuffix(rawPath, attachmentUploadSuffix)
	if !found {
		return "", "", false
	}
	issue, ok := issueDetailSegment(prefix)
	return issue, "", ok
}

func (h *attachmentUploadHandler) sign(purpose, actor, session, issue, note, nonce string) string {
	scope, _ := json.Marshal([7]string{"workspace.attachment.upload", purpose, actor, session, issue, note, nonce})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) rehearsalAttachmentUpload(w http.ResponseWriter, r *http.Request, issue, note string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if !issues.ValidID(issue) || (note != "" && !issues.ValidID(note)) {
		attachmentUploadFailure(w, issues.ErrAttachmentUnavailable)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		methodNotAllowed(w, "GET, POST")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_attachment_upload_form")
		return
	}
	if r.Method == http.MethodPost {
		if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
			writeIssueError(w, http.StatusForbidden, "invalid_origin")
			return
		}
	}
	policy, err := s.attachmentUpload.service.ReadAttachmentUpload(r.Context(), actor, issue, note)
	if err != nil {
		attachmentUploadFailure(w, err)
		return
	}
	if policy.IssueID != issue || policy.NoteID != note || !issues.ValidID(policy.ProjectID) ||
		policy.MaxFiles < 1 || policy.MaxFiles > maxUploadParts || policy.MaxBytes < 1 ||
		policy.MaxBytes > maxUploadPayloadBytes/int64(policy.MaxFiles) {
		writeIssueError(w, http.StatusInternalServerError, "attachment_upload_failed")
		return
	}
	if r.Method == http.MethodPost {
		s.submitRehearsalAttachmentUpload(w, r, actor, session, policy)
		return
	}
	if policy.ReadOnly {
		attachmentUploadFailure(w, issues.ErrAttachmentUploadReadOnly)
		return
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		attachmentUploadFailure(w, err)
		return
	}
	key := base64.RawURLEncoding.EncodeToString(nonce[:])
	form := attachmentUploadForm{
		Action: attachmentUploadPath(issue, note), Cancel: attachmentWorkspace(policy.ProjectID, issue),
		FormToken:     s.attachmentUpload.sign("form", actor, session, issue, note, key),
		SubmissionKey: key + "." + s.attachmentUpload.sign("submission", actor, session, issue, note, key),
		MaxBytes:      policy.MaxBytes, MaxFiles: policy.MaxFiles,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = attachmentUploadTemplate.Execute(w, form)
}

func (s *Server) submitRehearsalAttachmentUpload(w http.ResponseWriter, r *http.Request, actor, session string, policy issues.AttachmentUploadPolicy) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	boundary := params["boundary"]
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "multipart/form-data" ||
		len(params) != 1 || boundary == "" || len(boundary) > 70 || r.Body == nil {
		writeIssueError(w, http.StatusUnsupportedMediaType, "unsupported_form")
		return
	}
	budget := policy.MaxBytes*int64(policy.MaxFiles) + int64(policy.MaxFiles+2)*maxUploadPartOverhead
	if r.ContentLength > budget {
		attachmentUploadFailure(w, issues.ErrAttachmentUploadTooLarge)
		return
	}
	body := http.MaxBytesReader(w, r.Body, budget)
	defer body.Close()
	files, fields, err := readAttachmentUploadForm(body, boundary, policy)
	if err != nil {
		attachmentUploadFailure(w, err)
		return
	}
	issue, note := policy.IssueID, policy.NoteID
	key, submissionSignature, found := strings.Cut(fields["submission_key"], ".")
	if !found || !signatureValue(key) ||
		!equalSignature(fields["form_token"], s.attachmentUpload.sign("form", actor, session, issue, note, key)) ||
		!equalSignature(submissionSignature, s.attachmentUpload.sign("submission", actor, session, issue, note, key)) {
		attachmentUploadFailure(w, errAttachmentUploadToken)
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	result, err := s.attachmentUpload.service.UploadAttachments(r.Context(), actor, issues.AttachmentUploadDraft{
		IssueID: issue, NoteID: note, SubmissionKey: key, Files: files,
	})
	if err != nil {
		attachmentUploadFailure(w, err)
		return
	}
	if !issues.ValidID(result.ProjectID) {
		writeIssueError(w, http.StatusInternalServerError, "attachment_upload_failed")
		return
	}
	http.Redirect(w, r, attachmentWorkspace(result.ProjectID, issue), http.StatusSeeOther)
}

var errAttachmentUploadToken = errors.New("invalid attachment upload form token")

func readAttachmentUploadForm(body io.Reader, boundary string, policy issues.AttachmentUploadPolicy) ([]issues.AttachmentUploadFile, map[string]string, error) {
	reader := multipart.NewReader(body, boundary)
	fields := make(map[string]string, 2)
	files := make([]issues.AttachmentUploadFile, 0, policy.MaxFiles)
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			// Count the whole request even when the multipart terminator came first.
			if _, err := io.Copy(io.Discard, body); err != nil {
				return nil, nil, malformedAttachmentUpload(err)
			}
			return files, fields, nil
		}
		if err != nil {
			return nil, nil, malformedAttachmentUpload(err)
		}
		dispositions := part.Header.Values("Content-Disposition")
		if len(dispositions) != 1 || len(dispositions[0]) > maxUploadPartOverhead ||
			len(part.Header.Values("Content-Transfer-Encoding")) != 0 {
			return nil, nil, issues.ErrInvalidAttachmentUpload
		}
		disposition, params, err := mime.ParseMediaType(dispositions[0])
		if err != nil || disposition != "form-data" {
			return nil, nil, issues.ErrInvalidAttachmentUpload
		}
		name := params["name"]
		switch name {
		case "form_token", "submission_key":
			if _, seen := fields[name]; seen || len(params) != 1 {
				return nil, nil, errAttachmentUploadToken
			}
			value, err := io.ReadAll(io.LimitReader(part, maxUploadFormFieldBytes+1))
			if err != nil {
				return nil, nil, malformedAttachmentUpload(err)
			}
			if len(value) > maxUploadFormFieldBytes {
				return nil, nil, errAttachmentUploadToken
			}
			fields[name] = string(value)
		case "files":
			// Use the original decoded parameter. Part.FileName reduces it to a basename.
			filename := params["filename"]
			if len(params) != 2 || filename == "" || filename == "." || filename == ".." ||
				strings.ContainsAny(filename, "/\\") {
				return nil, nil, issues.ErrInvalidAttachmentUpload
			}
			if len(files) >= policy.MaxFiles {
				return nil, nil, issues.ErrAttachmentUploadTooLarge
			}
			content, err := io.ReadAll(io.LimitReader(part, policy.MaxBytes+1))
			if err != nil {
				return nil, nil, malformedAttachmentUpload(err)
			}
			if int64(len(content)) > policy.MaxBytes {
				return nil, nil, issues.ErrAttachmentUploadTooLarge
			}
			files = append(files, issues.AttachmentUploadFile{Name: filename, Content: content})
		default:
			return nil, nil, issues.ErrInvalidAttachmentUpload
		}
	}
}

func malformedAttachmentUpload(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return issues.ErrAttachmentUploadTooLarge
	}
	return issues.ErrInvalidAttachmentUpload
}

func attachmentWorkspace(project, issue string) string {
	values := url.Values{"project": {project}, "issue": {issue}}
	return workspacePath + "?" + values.Encode()
}

func attachmentUploadFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errAttachmentUploadToken):
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
	case errors.Is(err, issues.ErrAttachmentUnavailable):
		writeIssueError(w, http.StatusNotFound, "attachment_unavailable")
	case errors.Is(err, issues.ErrAttachmentUploadReadOnly):
		writeIssueError(w, http.StatusForbidden, "attachment_upload_read_only")
	case errors.Is(err, issues.ErrAttachmentUploadForbidden):
		writeIssueError(w, http.StatusForbidden, "attachment_upload_forbidden")
	case errors.Is(err, issues.ErrAttachmentUploadConflict):
		writeIssueError(w, http.StatusConflict, "submission_conflict")
	case errors.Is(err, issues.ErrAttachmentUploadTooLarge):
		writeIssueError(w, http.StatusRequestEntityTooLarge, "attachment_upload_too_large")
	case errors.Is(err, issues.ErrInvalidAttachmentUpload):
		writeIssueError(w, http.StatusUnprocessableEntity, "invalid_attachment_upload")
	default:
		writeIssueError(w, http.StatusInternalServerError, "attachment_upload_failed")
	}
}
