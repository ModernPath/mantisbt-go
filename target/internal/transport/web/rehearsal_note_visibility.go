package web

import (
	"context"
	"crypto/rand"
	"html/template"
	"net/http"
	"net/url"

	"mantisbtmodern.local/pilot/internal/issues"
)

const noteVisibilitySuffix = "/visibility"

type RehearsalNoteVisibility interface {
	ReadNoteVisibility(context.Context, string, string, string) (issues.NoteVisibilityState, error)
	ChangeNoteVisibility(context.Context, string, issues.NoteVisibilityDraft) (issues.NoteVisibilityState, error)
}

type noteVisibilityHandler struct {
	service RehearsalNoteVisibility
	secret  [32]byte
}

type noteVisibilityForm struct {
	Action, Visibility, FormToken string
	Version                       int64
}

var noteVisibilityTemplate = template.Must(template.New("note-visibility").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Change note visibility · MantisBT</title></head>
<body><main><h1 id="note-visibility-heading">Change note visibility</h1>
<form id="note-visibility-form" action="{{.Action}}" method="post" aria-labelledby="note-visibility-heading">
<input type="hidden" name="version" value="{{.Version}}">
<input type="hidden" name="form_token" value="{{.FormToken}}">
<label for="note-visibility-value">Visibility</label>
<select id="note-visibility-value" name="visibility">
<option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
<option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
</select>
<button type="submit">Save visibility</button>
</form></main></body></html>`))

func (s *Server) AttachRehearsalNoteVisibility(service RehearsalNoteVisibility) error {
	handler := &noteVisibilityHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.noteVisibility = handler
	return nil
}

func noteVisibilityPath(issue, note string) string {
	return issueDetailPath + issue + issueNotesSuffix + "/" + note + noteVisibilitySuffix
}

func (h *noteVisibilityHandler) sign(actor, session, issue, note string, version int64) string {
	return signVersionedMutation(&h.secret, "workspace.note.visibility", actor, session, issue, note, version)
}

func (s *Server) rehearsalNoteVisibility(w http.ResponseWriter, r *http.Request, issue, note string) {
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
		state, err := s.noteVisibility.service.ReadNoteVisibility(r.Context(), actor, issue, note)
		if err != nil {
			noteMutationFailure(w, err, "note_visibility_failed")
			return
		}
		if state.IssueID != issue || state.NoteID != note || state.Version <= 0 ||
			(state.Visibility != "public" && state.Visibility != "private") {
			writeIssueError(w, http.StatusInternalServerError, "note_visibility_failed")
			return
		}
		form := noteVisibilityForm{
			Action: noteVisibilityPath(issue, note), Visibility: state.Visibility, Version: state.Version,
			FormToken: s.noteVisibility.sign(actor, session, issue, note, state.Version),
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = noteVisibilityTemplate.Execute(w, form)
	case http.MethodPost, http.MethodPatch:
		s.submitRehearsalNoteVisibility(w, r, actor, session, issue, note)
	default:
		methodNotAllowed(w, "GET, POST, PATCH")
	}
}

func (s *Server) submitRehearsalNoteVisibility(w http.ResponseWriter, r *http.Request, actor, session, issue, note string) {
	form, version, ok := s.readVersionedNoteForm(w, r, "visibility")
	if !ok {
		return
	}
	if len(form["form_token"]) != 1 ||
		!equalSignature(form.Get("form_token"), s.noteVisibility.sign(actor, session, issue, note, version)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	result, err := s.noteVisibility.service.ChangeNoteVisibility(r.Context(), actor, issues.NoteVisibilityDraft{
		IssueID: issue, NoteID: note, Visibility: form.Get("visibility"), ExpectedVersion: version,
	})
	if err != nil {
		noteMutationFailure(w, err, "note_visibility_failed")
		return
	}
	if result.IssueID != issue || result.NoteID != note || !issues.ValidID(result.ProjectID) {
		writeIssueError(w, http.StatusInternalServerError, "note_visibility_failed")
		return
	}
	values := url.Values{"project": {result.ProjectID}, "issue": {issue}}
	http.Redirect(w, r, workspacePath+"?"+values.Encode(), http.StatusSeeOther)
}
