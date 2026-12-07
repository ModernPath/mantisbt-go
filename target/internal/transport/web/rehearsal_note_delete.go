package web

import (
	"context"
	"crypto/rand"
	"html/template"
	"net/http"
	"net/url"

	"mantisbtmodern.local/pilot/internal/issues"
)

const noteDeleteSuffix = "/delete"

type RehearsalNoteDeleter interface {
	ReadNoteDelete(context.Context, string, string, string) (issues.NoteDeleteState, error)
	DeleteNote(context.Context, string, issues.NoteDeleteDraft) (issues.NoteDeleteState, error)
}

type noteDeleteHandler struct {
	service RehearsalNoteDeleter
	secret  [32]byte
}

type noteDeleteForm struct {
	Action, CancelURL, FormToken string
	Version                      int64
}

var noteDeleteTemplate = template.Must(template.New("note-delete").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Remove note · MantisBT</title></head>
<body><main><h1 id="note-delete-heading">Remove note</h1>
<p id="note-delete-description">Remove this note and its linked attachments? This action cannot be undone.</p>
<form id="note-delete-form" action="{{.Action}}" method="post" aria-labelledby="note-delete-heading" aria-describedby="note-delete-description">
<input type="hidden" name="version" value="{{.Version}}">
<input type="hidden" name="form_token" value="{{.FormToken}}">
<button type="submit" name="confirm" value="remove">Remove note</button>
<a href="{{.CancelURL}}">Cancel</a>
</form></main></body></html>`))

func (s *Server) AttachRehearsalNoteDelete(service RehearsalNoteDeleter) error {
	handler := &noteDeleteHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.noteDelete = handler
	return nil
}

func noteDeletePath(issue, note string) string {
	return issueDetailPath + issue + issueNotesSuffix + "/" + note + noteDeleteSuffix
}

func (h *noteDeleteHandler) sign(actor, session, issue, note string, version int64) string {
	return signVersionedMutation(&h.secret, "workspace.note.delete", actor, session, issue, note, version)
}

func (s *Server) rehearsalNoteDelete(w http.ResponseWriter, r *http.Request, issue, note string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if !issues.ValidID(issue) || !issues.ValidID(note) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	switch r.Method {
	case http.MethodGet:
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			writeIssueError(w, http.StatusBadRequest, "invalid_note_form")
			return
		}
		state, err := s.noteDelete.service.ReadNoteDelete(r.Context(), actor, issue, note)
		if err != nil {
			noteMutationFailure(w, err, "note_delete_failed")
			return
		}
		if state.IssueID != issue || state.NoteID != note || state.Version <= 0 || !issues.ValidID(state.ProjectID) {
			writeIssueError(w, http.StatusInternalServerError, "note_delete_failed")
			return
		}
		values := url.Values{"project": {state.ProjectID}, "issue": {issue}}
		form := noteDeleteForm{
			Action: noteDeletePath(issue, note), CancelURL: workspacePath + "?" + values.Encode(),
			FormToken: s.noteDelete.sign(actor, session, issue, note, state.Version), Version: state.Version,
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = noteDeleteTemplate.Execute(w, form)
	case http.MethodPost, http.MethodDelete:
		s.submitRehearsalNoteDelete(w, r, actor, session, issue, note)
	default:
		methodNotAllowed(w, "GET, POST, DELETE")
	}
}

func (s *Server) submitRehearsalNoteDelete(w http.ResponseWriter, r *http.Request, actor, session, issue, note string) {
	form, version, ok := s.readVersionedNoteForm(w, r, "confirm")
	if !ok {
		return
	}
	if len(form["form_token"]) != 1 ||
		!equalSignature(form.Get("form_token"), s.noteDelete.sign(actor, session, issue, note, version)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if form.Get("confirm") != "remove" {
		writeIssueError(w, http.StatusUnprocessableEntity, "confirmation_required")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	result, err := s.noteDelete.service.DeleteNote(r.Context(), actor, issues.NoteDeleteDraft{
		IssueID: issue, NoteID: note, ExpectedVersion: version,
	})
	if err != nil {
		noteMutationFailure(w, err, "note_delete_failed")
		return
	}
	if result.IssueID != issue || result.NoteID != note || !issues.ValidID(result.ProjectID) {
		writeIssueError(w, http.StatusInternalServerError, "note_delete_failed")
		return
	}
	values := url.Values{"project": {result.ProjectID}, "issue": {issue}}
	http.Redirect(w, r, workspacePath+"?"+values.Encode(), http.StatusSeeOther)
}
