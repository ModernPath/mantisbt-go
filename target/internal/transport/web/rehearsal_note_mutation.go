package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

func noteMutationSegments(rawTarget, mutationSuffix string) (string, string, bool) {
	rawPath, _, _ := strings.Cut(rawTarget, "?")
	prefix, suffix := strings.CutSuffix(rawPath, mutationSuffix)
	if !suffix {
		return "", "", false
	}
	issuePath, note, found := strings.Cut(prefix, issueNotesSuffix+"/")
	if !found || note == "" || strings.Contains(note, "/") {
		return "", "", false
	}
	issue, ok := issueDetailSegment(issuePath)
	return issue, note, ok
}

func signVersionedMutation(secret *[32]byte, purpose, actor, session, issue, resource string, version int64) string {
	scope, _ := json.Marshal([6]string{purpose, actor, session, issue, resource, strconv.FormatInt(version, 10)})
	mac := hmac.New(sha256.New, secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) readVersionedNoteForm(w http.ResponseWriter, r *http.Request, field string) (url.Values, int64, bool) {
	form, ok := s.readVersionedMutationForm(w, r, "invalid_note_form", "note_form_too_large")
	if !ok {
		return nil, 0, false
	}
	version, ok := versionedFormVersion(form, 1)
	if !ok || !validVersionedNoteFields(form, field) {
		writeIssueError(w, http.StatusBadRequest, "invalid_note_form")
		return nil, 0, false
	}
	return form, version, true
}

func (s *Server) readVersionedMutationForm(w http.ResponseWriter, r *http.Request, invalidForm, tooLargeCode string) (url.Values, bool) {
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		writeIssueError(w, http.StatusForbidden, "invalid_origin")
		return nil, false
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, invalidForm)
		return nil, false
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "application/x-www-form-urlencoded" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		writeIssueError(w, http.StatusUnsupportedMediaType, "unsupported_form")
		return nil, false
	}
	if r.Body == nil {
		writeIssueError(w, http.StatusBadRequest, invalidForm)
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxNoteFormBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeIssueError(w, http.StatusRequestEntityTooLarge, tooLargeCode)
		return nil, false
	}
	form, parseErr := url.ParseQuery(string(body))
	if err != nil || parseErr != nil {
		writeIssueError(w, http.StatusBadRequest, invalidForm)
		return nil, false
	}
	return form, true
}

func versionedFormVersion(form url.Values, minimum int64) (int64, bool) {
	rawVersion := form.Get("version")
	version, err := strconv.ParseInt(rawVersion, 10, 64)
	return version, err == nil && len(form["version"]) == 1 && version >= minimum && strconv.FormatInt(version, 10) == rawVersion
}

func validVersionedNoteFields(form url.Values, valueField string) bool {
	for field, values := range form {
		switch field {
		case valueField, "version":
			if !validField(values) {
				return false
			}
		case "form_token":
			// Reject missing, repeated and malformed proof uniformly after parsing.
		default:
			return false
		}
	}
	return true
}

func noteMutationFailure(w http.ResponseWriter, err error, code string) {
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
		writeIssueError(w, http.StatusInternalServerError, code)
	}
}
