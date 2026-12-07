package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

const maxNoteFormBytes = 1 << 20

type RehearsalNoteCreator interface {
	CreateNote(context.Context, string, issues.NoteDraft) (issues.NoteCreation, error)
}

type noteCreateHandler struct {
	service RehearsalNoteCreator
	secret  [32]byte
}

type noteCreateForm struct {
	Action, Token, SubmissionKey string
}

func (s *Server) AttachRehearsalNoteCreate(service RehearsalNoteCreator) error {
	handler := &noteCreateHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.noteCreate = handler
	return nil
}

func (h *noteCreateHandler) form(actor, session, issue string) (*noteCreateForm, error) {
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	key := base64.RawURLEncoding.EncodeToString(nonce[:])
	return &noteCreateForm{
		Action:        issueDetailPath + issue + issueNotesSuffix,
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

func (s *Server) createRehearsalIssueNote(w http.ResponseWriter, r *http.Request, actor, session, issue string) {
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		writeIssueError(w, http.StatusForbidden, "invalid_origin")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_note_form")
		return
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "application/x-www-form-urlencoded" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		writeIssueError(w, http.StatusUnsupportedMediaType, "unsupported_form")
		return
	}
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
	form, parseErr := url.ParseQuery(string(body))
	if err != nil || parseErr != nil || !validNoteCreateFields(form) {
		writeIssueError(w, http.StatusBadRequest, "invalid_note_form")
		return
	}

	key, signature, present := strings.Cut(form.Get("submission_key"), ".")
	if !present || len(form["submission_key"]) != 1 || len(form["form_token"]) != 1 || !signatureValue(key) ||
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
		IssueID: issue, Body: form.Get("body"), Visibility: form.Get("visibility"), SubmissionKey: key,
	})
	switch {
	case errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
	case errors.Is(err, issues.ErrNoteReadOnly):
		writeIssueError(w, http.StatusForbidden, "note_read_only")
	case errors.Is(err, issues.ErrNoteForbidden):
		writeIssueError(w, http.StatusForbidden, "note_forbidden")
	case errors.Is(err, issues.ErrNoteConflict):
		writeIssueError(w, http.StatusConflict, "submission_conflict")
	case errors.Is(err, issues.ErrInvalidNote):
		writeIssueError(w, http.StatusUnprocessableEntity, "invalid_note")
	case err != nil || !issues.ValidID(result.ProjectID):
		writeIssueError(w, http.StatusInternalServerError, "note_create_failed")
	default:
		values := url.Values{"project": {result.ProjectID}, "issue": {issue}}
		http.Redirect(w, r, workspacePath+"?"+values.Encode(), http.StatusSeeOther)
	}
}

func validNoteCreateFields(form url.Values) bool {
	for field, values := range form {
		switch field {
		case "body", "visibility":
			if !validField(values) {
				return false
			}
		case "form_token", "submission_key":
			// Reject missing, repeated and malformed proof uniformly after parsing.
		default:
			return false
		}
	}
	return true
}
