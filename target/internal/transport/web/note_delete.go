package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

var noteDeleteTemplate = template.Must(template.New("note-delete").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Remove note · MantisBT</title></head>
<body><main><h1 id="note-delete-heading">Remove note</h1>
<p id="note-delete-context">Remove this note and its linked attachments?</p>
<form id="note-delete-form" action="{{.Action}}" method="post" aria-labelledby="note-delete-heading" aria-describedby="note-delete-context">
<input type="hidden" name="version" value="{{.Version}}">
<input type="hidden" name="form_token" value="{{.Token}}">
<button type="submit" name="confirm" value="remove">Remove note</button>
<a href="{{.Cancel}}">Cancel</a>
</form></main></body></html>`))

type noteDeleteHandler struct {
	service issues.NoteDeleter
	secret  [32]byte
}

func (s *Server) AttachNoteDeletion(service issues.NoteDeleter) error {
	handler := &noteDeleteHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.noteDelete = handler
	return nil
}

func noteDeleteSegments(rawTarget string) (issue, note string, found bool) {
	path, _, _ := strings.Cut(rawTarget, "?")
	prefix, inside := strings.CutPrefix(path, issueDetailPath)
	if !inside {
		return "", "", false
	}
	pair, suffix := strings.CutSuffix(prefix, "/delete")
	issue, note, split := strings.Cut(pair, "/notes/")
	return issue, note, suffix && split && issue != "" && note != "" && !strings.Contains(issue, "/") && !strings.Contains(note, "/")
}

func noteDeletePath(issue, note string) string {
	return issueDetailPath + issue + "/notes/" + note + "/delete"
}

func (h *noteDeleteHandler) sign(actor, session, issue, note, version string) string {
	scope, _ := json.Marshal([6]string{"workspace.note.delete", actor, session, issue, note, version})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Epic 945 U4: the normal Inspector confirmation is bound to the current
// actor, session, owning issue, exact note, and optimistic version.
func (s *Server) deleteIssueNote(w http.ResponseWriter, r *http.Request, issue, note string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		methodNotAllowed(w, "GET, POST")
		return
	}
	if s.noteDelete == nil || !issues.ValidID(issue) || !issues.ValidID(note) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_note_form")
		return
	}
	if r.Method == http.MethodGet {
		state, err := s.noteDelete.service.ReadNoteDelete(r.Context(), actor, issue, note)
		if err != nil || !issues.ValidID(state.ProjectID) || state.Version < 1 {
			writeNoteMutationError(w, err, "note_delete_failed")
			return
		}
		version := strconv.FormatInt(state.Version, 10)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = noteDeleteTemplate.Execute(w, struct{ Action, Cancel, Version, Token string }{
			Action: noteDeletePath(issue, note), Cancel: noteEditReturn(state.ProjectID, issue),
			Version: version, Token: s.noteDelete.sign(actor, session, issue, note, version),
		})
		return
	}

	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		writeIssueError(w, http.StatusForbidden, "invalid_origin")
		return
	}
	if !s.allowMutation(w, actor) {
		return
	}
	form, status := readVersionedNoteForm(w, r, "confirm")
	if status != 0 {
		writeIssueError(w, status, "invalid_note_form")
		return
	}
	versionText := form.Get("version")
	version, err := strconv.ParseInt(versionText, 10, 64)
	if err != nil || version < 1 || strconv.FormatInt(version, 10) != versionText ||
		!equalSignature(form.Get("form_token"), s.noteDelete.sign(actor, session, issue, note, versionText)) {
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
	state, err := s.noteDelete.service.DeleteNote(r.Context(), actor, issues.NoteDeleteDraft{IssueID: issue, NoteID: note, Version: version})
	if err != nil || !issues.ValidID(state.ProjectID) {
		writeNoteMutationError(w, err, "note_delete_failed")
		return
	}
	http.Redirect(w, r, noteEditReturn(state.ProjectID, issue), http.StatusSeeOther)
}
