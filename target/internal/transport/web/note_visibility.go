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

var noteVisibilityTemplate = template.Must(template.New("note-visibility").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Change visibility · MantisBT</title></head>
<body><main><h1>Change visibility</h1><form id="note-visibility-form" method="post" action="{{.Action}}">
<input type="hidden" name="form_token" value="{{.Token}}">
<input type="hidden" name="version" value="{{.Version}}">
<label for="note-visibility">Visibility</label>
<select id="note-visibility" name="visibility" required>
<option value="public"{{if eq .Visibility "public"}} selected{{end}}>Public</option>
<option value="private"{{if eq .Visibility "private"}} selected{{end}}>Private</option>
</select>
<button type="submit">Save visibility</button> <a href="{{.Cancel}}">Cancel</a>
</form></main></body></html>`))

type noteVisibilityHandler struct {
	service issues.NoteVisibilityWriter
	secret  [32]byte
}

func (s *Server) AttachNoteVisibility(service issues.NoteVisibilityWriter) error {
	handler := &noteVisibilityHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.noteVisibility = handler
	return nil
}

func noteVisibilitySegments(rawTarget string) (issue, note string, found bool) {
	path, _, _ := strings.Cut(rawTarget, "?")
	prefix, inside := strings.CutPrefix(path, issueDetailPath)
	if !inside {
		return "", "", false
	}
	pair, suffix := strings.CutSuffix(prefix, "/visibility")
	issue, note, split := strings.Cut(pair, "/notes/")
	return issue, note, suffix && split && issue != "" && note != "" && !strings.Contains(issue, "/") && !strings.Contains(note, "/")
}

func noteVisibilityPath(issue, note string) string {
	return issueDetailPath + issue + "/notes/" + note + "/visibility"
}

func (h *noteVisibilityHandler) sign(actor, session, issue, note, version string) string {
	scope, _ := json.Marshal([6]string{"workspace.note.visibility", actor, session, issue, note, version})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Epic 945 U3: use the Inspector's authorized, versioned visibility action.
func (s *Server) changeIssueNoteVisibility(w http.ResponseWriter, r *http.Request, issue, note string) {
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
	if s.noteVisibility == nil || !issues.ValidID(issue) || !issues.ValidID(note) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_note_form")
		return
	}
	if r.Method == http.MethodGet {
		state, err := s.noteVisibility.service.ReadNoteVisibility(r.Context(), actor, issue, note)
		if err != nil || !issues.ValidID(state.ProjectID) {
			writeNoteMutationError(w, err, "note_visibility_failed")
			return
		}
		version := strconv.FormatInt(state.Version, 10)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = noteVisibilityTemplate.Execute(w, struct{ Action, Cancel, Version, Token, Visibility string }{
			Action: noteVisibilityPath(issue, note), Cancel: noteEditReturn(state.ProjectID, issue), Version: version,
			Token: s.noteVisibility.sign(actor, session, issue, note, version), Visibility: state.Visibility,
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
	form, status := readVersionedNoteForm(w, r, "visibility")
	if status != 0 {
		writeIssueError(w, status, "invalid_note_form")
		return
	}
	versionText := form.Get("version")
	version, err := strconv.ParseInt(versionText, 10, 64)
	if err != nil || version < 1 || strconv.FormatInt(version, 10) != versionText ||
		!equalSignature(form.Get("form_token"), s.noteVisibility.sign(actor, session, issue, note, versionText)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	state, err := s.noteVisibility.service.ChangeNoteVisibility(r.Context(), actor, issues.NoteVisibilityDraft{
		IssueID: issue, NoteID: note, Visibility: form.Get("visibility"), Version: version,
	})
	if err != nil || !issues.ValidID(state.ProjectID) {
		writeNoteMutationError(w, err, "note_visibility_failed")
		return
	}
	http.Redirect(w, r, noteEditReturn(state.ProjectID, issue), http.StatusSeeOther)
}
