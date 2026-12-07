package web

import (
	"context"
	"crypto/rand"
	"errors"
	"html/template"
	"net/http"

	"mantisbtmodern.local/pilot/internal/issues"
)

const attachmentRemoveSuffix = "/delete"

type RehearsalAttachmentRemover interface {
	ReadAttachmentRemoval(context.Context, string, string, string) (issues.AttachmentRemovalState, error)
	RemoveAttachment(context.Context, string, issues.AttachmentRemovalDraft) (issues.AttachmentRemovalState, error)
}

type attachmentRemoveHandler struct {
	service RehearsalAttachmentRemover
	secret  [32]byte
}

type attachmentRemoveForm struct {
	Action, CancelURL, Filename, FormToken string
	Version                                int64
}

var attachmentRemoveTemplate = template.Must(template.New("attachment-remove").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Remove attachment · MantisBT</title></head>
<body><main><h1 id="attachment-remove-heading">Remove attachment</h1>
<p id="attachment-remove-description">Remove <strong>{{.Filename}}</strong>? This action cannot be undone.</p>
<form id="attachment-remove-form" action="{{.Action}}" method="post" aria-labelledby="attachment-remove-heading" aria-describedby="attachment-remove-description">
<input type="hidden" name="version" value="{{.Version}}">
<input type="hidden" name="form_token" value="{{.FormToken}}">
<button type="submit" name="confirm" value="remove">Remove attachment</button>
<a href="{{.CancelURL}}">Cancel</a>
</form></main></body></html>`))

func (s *Server) AttachRehearsalAttachmentRemoval(service RehearsalAttachmentRemover) error {
	handler := &attachmentRemoveHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.attachmentRemove = handler
	return nil
}

func attachmentRemovePath(issue, attachment string) string {
	return issueDetailPath + issue + "/attachments/" + attachment + attachmentRemoveSuffix
}

func (h *attachmentRemoveHandler) sign(actor, session, issue, attachment string, version int64) string {
	return signVersionedMutation(&h.secret, "workspace.attachment.remove", actor, session, issue, attachment, version)
}

func (s *Server) rehearsalAttachmentRemoval(w http.ResponseWriter, r *http.Request, issue, attachment string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if !issues.ValidID(issue) || !issues.ValidID(attachment) {
		attachmentRemovalFailure(w, issues.ErrAttachmentUnavailable)
		return
	}

	switch r.Method {
	case http.MethodGet:
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			writeIssueError(w, http.StatusBadRequest, "invalid_attachment_remove_form")
			return
		}
		state, err := s.attachmentRemove.service.ReadAttachmentRemoval(r.Context(), actor, issue, attachment)
		if err != nil {
			attachmentRemovalFailure(w, err)
			return
		}
		if !validAttachmentRemovalState(state, issue, attachment) {
			writeIssueError(w, http.StatusInternalServerError, "attachment_remove_failed")
			return
		}
		form := attachmentRemoveForm{
			Action: attachmentRemovePath(issue, attachment), CancelURL: attachmentWorkspace(state.ProjectID, issue),
			Filename: state.Filename, Version: state.NoteVersion,
			FormToken: s.attachmentRemove.sign(actor, session, issue, attachment, state.NoteVersion),
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = attachmentRemoveTemplate.Execute(w, form)
	case http.MethodPost, http.MethodDelete:
		s.submitRehearsalAttachmentRemoval(w, r, actor, session, issue, attachment)
	default:
		methodNotAllowed(w, "GET, POST, DELETE")
	}
}

func (s *Server) submitRehearsalAttachmentRemoval(w http.ResponseWriter, r *http.Request, actor, session, issue, attachment string) {
	form, ok := s.readVersionedMutationForm(w, r, "invalid_attachment_remove_form", "attachment_remove_form_too_large")
	if !ok {
		return
	}
	for field := range form {
		switch field {
		case "version", "form_token", "confirm":
		default:
			writeIssueError(w, http.StatusBadRequest, "invalid_attachment_remove_form")
			return
		}
	}
	version, ok := versionedFormVersion(form, 0)
	if !ok {
		writeIssueError(w, http.StatusBadRequest, "invalid_attachment_remove_form")
		return
	}
	if len(form["form_token"]) != 1 ||
		!equalSignature(form.Get("form_token"), s.attachmentRemove.sign(actor, session, issue, attachment, version)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if len(form["confirm"]) != 1 || form.Get("confirm") != "remove" {
		writeIssueError(w, http.StatusUnprocessableEntity, "confirmation_required")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	result, err := s.attachmentRemove.service.RemoveAttachment(r.Context(), actor, issues.AttachmentRemovalDraft{
		IssueID: issue, AttachmentID: attachment, ExpectedNoteVersion: version,
	})
	if err != nil {
		attachmentRemovalFailure(w, err)
		return
	}
	if !validAttachmentRemovalState(result, issue, attachment) || result.NoteVersion != version {
		writeIssueError(w, http.StatusInternalServerError, "attachment_remove_failed")
		return
	}
	http.Redirect(w, r, attachmentWorkspace(result.ProjectID, issue), http.StatusSeeOther)
}

func validAttachmentRemovalState(state issues.AttachmentRemovalState, issue, attachment string) bool {
	return state.IssueID == issue && state.AttachmentID == attachment && issues.ValidID(state.ProjectID) &&
		((state.NoteID == "" && state.NoteVersion == 0) || (issues.ValidID(state.NoteID) && state.NoteVersion > 0))
}

func attachmentRemovalFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, issues.ErrAttachmentUnavailable):
		writeIssueError(w, http.StatusNotFound, "attachment_unavailable")
	case errors.Is(err, issues.ErrAttachmentRemovalReadOnly):
		writeIssueError(w, http.StatusForbidden, "attachment_remove_read_only")
	case errors.Is(err, issues.ErrAttachmentRemovalForbidden):
		writeIssueError(w, http.StatusForbidden, "attachment_remove_forbidden")
	case errors.Is(err, issues.ErrNoteStale):
		writeIssueError(w, http.StatusConflict, "note_stale")
	case errors.Is(err, issues.ErrInvalidAttachmentRemoval):
		writeIssueError(w, http.StatusUnprocessableEntity, "invalid_attachment_removal")
	default:
		writeIssueError(w, http.StatusInternalServerError, "attachment_remove_failed")
	}
}
