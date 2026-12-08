package web

import (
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
	"strconv"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

var noteEditTemplate = template.Must(template.New("note-edit").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Edit note · MantisBT</title></head>
<body><main><h1>Edit note</h1><form id="note-edit-form" method="post" action="{{.Action}}">
<input type="hidden" name="form_token" value="{{.Token}}">
<input type="hidden" name="version" value="{{.Version}}">
<label for="note-edit-body">Note</label><textarea id="note-edit-body" name="note" rows="8" required>{{.Body}}</textarea>
<button type="submit">Save note</button> <a href="{{.Cancel}}">Cancel</a>
</form></main></body></html>`))

type noteEditHandler struct {
	service issues.NoteEditor
	secret  [32]byte
}

func (s *Server) AttachNoteEditing(service issues.NoteEditor) error {
	handler := &noteEditHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.noteEdit = handler
	return nil
}

func noteEditSegments(rawTarget string) (issue, note string, found bool) {
	path, _, _ := strings.Cut(rawTarget, "?")
	prefix, inside := strings.CutPrefix(path, issueDetailPath)
	if !inside {
		return "", "", false
	}
	pair, suffix := strings.CutSuffix(prefix, "/body")
	issue, note, split := strings.Cut(pair, "/notes/")
	return issue, note, suffix && split && issue != "" && note != "" && !strings.Contains(issue, "/") && !strings.Contains(note, "/")
}

func noteEditPath(issue, note string) string {
	return issueDetailPath + issue + "/notes/" + note + "/body"
}

func noteEditReturn(project, issue string) string {
	return queueURL(reporting.Request{Project: project}, 0, issue) + "#issue-inspector"
}

func (h *noteEditHandler) sign(actor, session, issue, note, version string) string {
	scope, _ := json.Marshal([6]string{"workspace.note.edit", actor, session, issue, note, version})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Epic 945 U2: the ordinary Inspector links to the authorized editor, which
// submits a proof bound to this session, issue, note and optimistic version.
func (s *Server) editIssueNote(w http.ResponseWriter, r *http.Request, issue, note string) {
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
	if s.noteEdit == nil || !issues.ValidID(issue) || !issues.ValidID(note) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_note_form")
		return
	}
	if r.Method == http.MethodGet {
		state, err := s.noteEdit.service.ReadNoteEdit(r.Context(), actor, issue, note)
		if err != nil {
			writeNoteEditError(w, err)
			return
		}
		version := strconv.FormatInt(state.Version, 10)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = noteEditTemplate.Execute(w, struct{ Action, Cancel, Version, Token, Body string }{
			Action: noteEditPath(issue, note), Cancel: noteEditReturn(state.ProjectID, issue), Version: version,
			Token: s.noteEdit.sign(actor, session, issue, note, version), Body: state.Body,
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
	form, status := readNoteEditForm(w, r)
	if status != 0 {
		writeIssueError(w, status, "invalid_note_form")
		return
	}
	versionText := form.Get("version")
	version, err := strconv.ParseInt(versionText, 10, 64)
	if err != nil || version < 1 || strconv.FormatInt(version, 10) != versionText ||
		!equalSignature(form.Get("form_token"), s.noteEdit.sign(actor, session, issue, note, versionText)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	state, err := s.noteEdit.service.EditNote(r.Context(), actor, issues.NoteEditDraft{
		IssueID: issue, NoteID: note, Body: form.Get("note"), Version: version,
	})
	if err != nil || !issues.ValidID(state.ProjectID) {
		writeNoteEditError(w, err)
		return
	}
	http.Redirect(w, r, noteEditReturn(state.ProjectID, issue), http.StatusSeeOther)
}

func readNoteEditForm(w http.ResponseWriter, r *http.Request) (url.Values, int) {
	return readVersionedNoteForm(w, r, "note")
}

func readVersionedNoteForm(w http.ResponseWriter, r *http.Request, field string) (url.Values, int) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "application/x-www-form-urlencoded" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		return nil, http.StatusUnsupportedMediaType
	}
	if r.Body == nil {
		return nil, http.StatusBadRequest
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxNoteFormBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return nil, http.StatusRequestEntityTooLarge
	}
	form, parseErr := url.ParseQuery(string(body))
	if err != nil || parseErr != nil || len(form) != 3 || len(form[field]) != 1 ||
		len(form["version"]) != 1 || len(form["form_token"]) != 1 {
		return nil, http.StatusBadRequest
	}
	return form, 0
}

func writeNoteEditError(w http.ResponseWriter, err error) {
	writeNoteMutationError(w, err, "note_edit_failed")
}

func writeNoteMutationError(w http.ResponseWriter, err error, failureCode string) {
	switch {
	case errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
	case errors.Is(err, issues.ErrNoteReadOnly):
		writeIssueError(w, http.StatusForbidden, "note_read_only")
	case errors.Is(err, issues.ErrNoteForbidden):
		writeIssueError(w, http.StatusForbidden, "note_forbidden")
	case errors.Is(err, issues.ErrNoteStale):
		writeIssueError(w, http.StatusConflict, "note_stale")
	case errors.Is(err, issues.ErrInvalidNote):
		writeIssueError(w, http.StatusUnprocessableEntity, "invalid_note")
	default:
		writeIssueError(w, http.StatusInternalServerError, failureCode)
	}
}
