package web

import (
	"bytes"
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
	"net/http"
	"net/url"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const maxNoteFormBytes = issues.NoteFormScalarBytes

type noteCreateHandler struct {
	service issues.NoteCreator
	secret  [32]byte
}

type noteCreateForm struct {
	Action, Token, SubmissionKey string
	Attachments                  *issues.AttachmentUploadPolicy
	AllowPrivate                 bool
	Body, Visibility             string
}

const noteComposer = `{{define "note-composer"}}<form id="note-create-form" method="post" action="{{.Action}}"{{if .Attachments}} enctype="multipart/form-data"{{end}}>
<input type="hidden" name="form_token" value="{{.Token}}">
<input type="hidden" name="submission_key" value="{{.SubmissionKey}}">
<label for="issue-note-body">Note</label><textarea id="issue-note-body" name="note" required>
{{.Body}}</textarea>
<label for="issue-note-visibility">Visibility</label><select id="issue-note-visibility" name="visibility" required>
{{if and (eq .Visibility "private") (not .AllowPrivate)}}<option value="" disabled selected>Private visibility is unavailable. Choose a visibility.</option>{{end}}
<option value="public"{{if ne .Visibility "private"}} selected{{end}}>Public</option>{{if .AllowPrivate}}<option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>{{end}}
</select>{{template "attachment-picker" .Attachments}}<button type="submit">Add note</button></form>{{end}}`

var noteAttachmentRefusal = template.Must(template.New("note-attachment-refusal").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Add a note · MantisBT</title></head>
<body><main><h1>Add a note</h1><p role="alert" data-error-code="{{.Code}}">{{.Message}}</p>
{{template "note-composer" .Form}}<p><a href="{{.ReturnURL}}">Back to issue</a></p></main>
{{template "attachment-picker-script" .}}</body></html>` + noteComposer + attachmentPickerTemplate))

type noteAttachmentPolicyReader interface {
	NoteAttachmentFormPolicy(ctx context.Context, actor, issueID string) (issues.AttachmentUploadPolicy, error)
}

func (s *Server) AttachNoteCreation(service issues.NoteCreator) error {
	handler := &noteCreateHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.noteCreate = handler
	return nil
}

func noteCreateSegment(rawTarget string) (string, bool) {
	rawPath, _, _ := strings.Cut(rawTarget, "?")
	segment, found := strings.CutPrefix(rawPath, issueDetailPath)
	issue, suffix := strings.CutSuffix(segment, "/notes")
	return issue, found && suffix && issue != "" && !strings.Contains(issue, "/")
}

func (h *noteCreateHandler) form(actor, session, issue string) (*noteCreateForm, error) {
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	key := base64.RawURLEncoding.EncodeToString(nonce[:])
	return &noteCreateForm{
		Action:        issueDetailPath + issue + "/notes",
		Token:         h.sign("form", actor, session, issue, key),
		SubmissionKey: key + "." + h.sign("submission", actor, session, issue, key),
	}, nil
}

func (h *noteCreateHandler) sign(purpose, actor, session, issue, key string) string {
	scope, _ := json.Marshal([6]string{"workspace.note.create", purpose, actor, session, issue, key})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Epic 945 S1 and S2: use verified session identity and an exact-origin form proof.
func (s *Server) createIssueNote(w http.ResponseWriter, r *http.Request, issue string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "POST")
		return
	}
	if s.noteCreate == nil || !issues.ValidID(issue) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		writeIssueError(w, http.StatusForbidden, "invalid_origin")
		return
	}
	if !s.allowMutation(w, actor) {
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_note_form")
		return
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 {
		writeIssueError(w, http.StatusUnsupportedMediaType, "unsupported_form")
		return
	}
	var form url.Values
	var attachments issues.ParentAttachmentBatch
	switch {
	case media == "multipart/form-data":
		var status int
		form, attachments, status = readParentAttachmentMultipart(w, r, maxNoteFormBytes, issues.NoteFormScalarParts)
		if status != 0 {
			writeIssueError(w, status, "invalid_note_form")
			return
		}
	case media == "application/x-www-form-urlencoded" &&
		(len(params) == 0 || (len(params) == 1 && strings.EqualFold(params["charset"], "UTF-8"))):
		if r.Body == nil {
			writeIssueError(w, http.StatusBadRequest, "invalid_note_form")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxNoteFormBytes))
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeIssueError(w, http.StatusRequestEntityTooLarge, "note_form_too_large")
			return
		}
		var parseErr error
		form, parseErr = url.ParseQuery(string(body))
		if err != nil || parseErr != nil {
			writeIssueError(w, http.StatusBadRequest, "invalid_note_form")
			return
		}
	default:
		writeIssueError(w, http.StatusUnsupportedMediaType, "unsupported_form")
		return
	}
	if !validNoteCreateFields(form) {
		writeIssueError(w, http.StatusBadRequest, "invalid_note_form")
		return
	}
	key, signature, present := strings.Cut(form.Get("submission_key"), ".")
	if !present || !signatureValue(key) ||
		!equalSignature(form.Get("form_token"), s.noteCreate.sign("form", actor, session, issue, key)) ||
		!equalSignature(signature, s.noteCreate.sign("submission", actor, session, issue, key)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}

	result, err := s.noteCreate.service.CreateNote(r.Context(), actor, issues.NoteDraft{
		IssueID: issue, Body: form.Get("note"), Visibility: form.Get("visibility"), SubmissionKey: key, Attachments: attachments,
	})
	switch {
	case errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
	case errors.Is(err, issues.ErrNoteReadOnly):
		writeIssueError(w, http.StatusForbidden, "note_read_only")
	case errors.Is(err, issues.ErrNoteForbidden):
		writeIssueError(w, http.StatusForbidden, "note_forbidden")
	case errors.Is(err, issues.ErrAttachmentUploadForbidden):
		writeIssueError(w, http.StatusForbidden, "attachment_upload_forbidden")
	case errors.Is(err, issues.ErrAttachmentUnavailable):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
	case errors.Is(err, issues.ErrAttachmentUploadTooLarge):
		s.restoreNoteAttachmentForm(w, r, actor, issue, form, http.StatusRequestEntityTooLarge, "attachment_upload_too_large", "The files exceed the attachment limits. Choose files again.")
	case errors.Is(err, issues.ErrInvalidAttachmentUpload):
		s.restoreNoteAttachmentForm(w, r, actor, issue, form, http.StatusUnprocessableEntity, "invalid_attachment", "One or more attachments are not allowed. Choose files again.")
	case errors.Is(err, issues.ErrNoteConflict):
		writeIssueError(w, http.StatusConflict, "submission_conflict")
	case errors.Is(err, issues.ErrInvalidNote):
		writeIssueError(w, http.StatusUnprocessableEntity, "invalid_note")
	case err != nil || !issues.ValidID(result.ProjectID):
		writeIssueError(w, http.StatusInternalServerError, "note_create_failed")
	default:
		target := queueURL(reporting.Request{Project: result.ProjectID}, 0, issue) + "#issue-inspector"
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
}

func (s *Server) restoreNoteAttachmentForm(w http.ResponseWriter, r *http.Request, actor, issue string, fields url.Values, status int, code, message string) {
	if s.issueDetails == nil || !strings.Contains(r.Header.Get("Accept"), "text/html") {
		writeIssueError(w, status, code)
		return
	}
	detail, err := s.issueDetails.GetIssue(r.Context(), actor, issue)
	if errors.Is(err, issues.ErrIssueUnavailable) || (err == nil && !detail.CanCreateNote) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	if err != nil {
		writeIssueError(w, http.StatusInternalServerError, "issue_read_failed")
		return
	}
	if current, active := s.sessions.Actor(requestSession(r)); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	form := noteCreateForm{
		Action: issueDetailPath + issue + "/notes", Token: fields.Get("form_token"), SubmissionKey: fields.Get("submission_key"),
		AllowPrivate: detail.CanCreatePrivateNote, Body: fields.Get("note"), Visibility: fields.Get("visibility"),
	}
	if reader, ok := s.noteCreate.service.(noteAttachmentPolicyReader); ok {
		if policy, err := reader.NoteAttachmentFormPolicy(r.Context(), actor, issue); err == nil {
			form.Attachments = &policy
		}
	}
	view := struct {
		Form                     noteCreateForm
		ReturnURL, Code, Message string
	}{form, queueURL(reporting.Request{Project: detail.Project.ID}, 0, issue) + "#issue-inspector", code, message}
	var body bytes.Buffer
	if err := noteAttachmentRefusal.Execute(&body, view); err != nil {
		writeIssueError(w, http.StatusInternalServerError, "note_form_unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body.Bytes())
}

func validNoteCreateFields(form url.Values) bool {
	if len(form["note"]) != 1 || len(form["visibility"]) != 1 {
		return false
	}
	for field, values := range form {
		switch field {
		case "note", "visibility", "form_token", "submission_key":
			if len(values) != 1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}
