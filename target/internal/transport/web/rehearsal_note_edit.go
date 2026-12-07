package web

import (
	"context"
	"crypto/rand"
	"html/template"
	"net/http"
	"net/url"

	"mantisbtmodern.local/pilot/internal/issues"
)

const noteEditBodySuffix = "/body"

type RehearsalNoteEditor interface {
	ReadNoteEdit(context.Context, string, string, string) (issues.NoteEditState, error)
	EditNote(context.Context, string, issues.NoteEditDraft) (issues.NoteEditState, error)
}

type noteEditHandler struct {
	service RehearsalNoteEditor
	secret  [32]byte
}

type noteEditForm struct {
	Action, Body, FormToken string
	Version                 int64
}

var noteEditTemplate = template.Must(template.New("note-edit").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Edit note · MantisBT</title></head>
<body><main><h1 id="note-edit-heading">Edit note</h1>
<form id="note-edit-form" action="{{.Action}}" method="post" aria-labelledby="note-edit-heading">
<input type="hidden" name="version" value="{{.Version}}">
<input type="hidden" name="form_token" value="{{.FormToken}}">
<label for="note-edit-body">Note</label>
<textarea id="note-edit-body" name="body" rows="8" required>
{{.Body}}</textarea>
<button type="submit">Save note</button>
</form></main></body></html>`))

func (s *Server) AttachRehearsalNoteEdit(service RehearsalNoteEditor) error {
	handler := &noteEditHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.noteEdit = handler
	return nil
}

func noteEditPath(issue, note string) string {
	return issueDetailPath + issue + issueNotesSuffix + "/" + note + noteEditBodySuffix
}

func issueNoteEditSegments(rawTarget string) (string, string, bool) {
	return noteMutationSegments(rawTarget, noteEditBodySuffix)
}

func (h *noteEditHandler) sign(actor, session, issue, note string, version int64) string {
	return signVersionedMutation(&h.secret, "workspace.note.edit.body", actor, session, issue, note, version)
}

func (s *Server) rehearsalNoteEdit(w http.ResponseWriter, r *http.Request, issue, note string) {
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
		state, err := s.noteEdit.service.ReadNoteEdit(r.Context(), actor, issue, note)
		if err != nil {
			noteEditFailure(w, err)
			return
		}
		if state.IssueID != issue || state.NoteID != note || state.Version <= 0 {
			writeIssueError(w, http.StatusInternalServerError, "note_edit_failed")
			return
		}
		form := noteEditForm{Action: noteEditPath(issue, note), Body: state.Body, Version: state.Version,
			FormToken: s.noteEdit.sign(actor, session, issue, note, state.Version)}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = noteEditTemplate.Execute(w, form)
	case http.MethodPost, http.MethodPatch:
		s.submitRehearsalNoteEdit(w, r, actor, session, issue, note)
	default:
		methodNotAllowed(w, "GET, POST, PATCH")
	}
}

func (s *Server) submitRehearsalNoteEdit(w http.ResponseWriter, r *http.Request, actor, session, issue, note string) {
	form, version, ok := s.readVersionedNoteForm(w, r, "body")
	if !ok {
		return
	}
	if len(form["form_token"]) != 1 ||
		!equalSignature(form.Get("form_token"), s.noteEdit.sign(actor, session, issue, note, version)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}

	result, err := s.noteEdit.service.EditNote(r.Context(), actor, issues.NoteEditDraft{
		IssueID: issue, NoteID: note, Body: form.Get("body"), ExpectedVersion: version,
	})
	if err != nil {
		noteEditFailure(w, err)
		return
	}
	if result.IssueID != issue || result.NoteID != note || !issues.ValidID(result.ProjectID) {
		writeIssueError(w, http.StatusInternalServerError, "note_edit_failed")
		return
	}
	values := url.Values{"project": {result.ProjectID}, "issue": {issue}}
	http.Redirect(w, r, workspacePath+"?"+values.Encode(), http.StatusSeeOther)
}

func noteEditFailure(w http.ResponseWriter, err error) {
	noteMutationFailure(w, err, "note_edit_failed")
}
