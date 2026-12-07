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
	"mantisbtmodern.local/pilot/internal/reporting"
)

const numericJumpPath = "/workspace/issues/jump"
const maxNumericJumpFormBytes = 8192

type LegacyIssueLookup interface {
	LookupLegacyIssue(context.Context, string, int32) (issues.IssueLocation, error)
}

type numericJumpHandler struct {
	lookup LegacyIssueLookup
	secret [32]byte
}

func (s *Server) AttachRehearsalNumericJump(lookup LegacyIssueLookup) error {
	handler := &numericJumpHandler{lookup: lookup}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.numericJump = handler
	return nil
}

func (h *numericJumpHandler) sign(actor, session string) string {
	scope, _ := json.Marshal([3]string{"workspace.issue.numeric_jump", actor, session})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) rehearsalNumericJump(w http.ResponseWriter, r *http.Request) {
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
	form, ok := s.readNumericJumpForm(w, r)
	if !ok {
		return
	}
	if len(form["form_token"]) != 1 || !equalSignature(form.Get("form_token"), s.numericJump.sign(actor, session)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	number, err := issues.LegacyReferenceNumber(form.Get("reference"))
	if err != nil {
		numericJumpFailure(w, err)
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	location, err := s.numericJump.lookup.LookupLegacyIssue(r.Context(), actor, number)
	if err != nil {
		numericJumpFailure(w, err)
		return
	}
	if !issues.ValidID(location.IssueID) || !issues.ValidID(location.ProjectID) {
		writeIssueError(w, http.StatusInternalServerError, "issue_lookup_failed")
		return
	}
	http.Redirect(w, r, queueURL(reporting.Request{Project: location.ProjectID}, 0, location.IssueID), http.StatusSeeOther)
}

func (s *Server) readNumericJumpForm(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		writeIssueError(w, http.StatusForbidden, "invalid_origin")
		return nil, false
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "application/x-www-form-urlencoded" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		writeIssueError(w, http.StatusUnsupportedMediaType, "unsupported_form")
		return nil, false
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.Body == nil {
		numericJumpFailure(w, issues.ErrInvalidLegacyReference)
		return nil, false
	}
	bodyReader := http.MaxBytesReader(w, r.Body, maxNumericJumpFormBytes)
	defer bodyReader.Close()
	body, err := io.ReadAll(bodyReader)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeIssueError(w, http.StatusRequestEntityTooLarge, "issue_reference_form_too_large")
		return nil, false
	}
	form, parseErr := url.ParseQuery(string(body))
	if err != nil || parseErr != nil || !validField(form["reference"]) {
		numericJumpFailure(w, issues.ErrInvalidLegacyReference)
		return nil, false
	}
	for field := range form {
		if field != "reference" && field != "form_token" {
			numericJumpFailure(w, issues.ErrInvalidLegacyReference)
			return nil, false
		}
	}
	return form, true
}

func numericJumpFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, issues.ErrInvalidLegacyReference):
		writeIssueError(w, http.StatusBadRequest, "invalid_issue_reference")
	case errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
	default:
		writeIssueError(w, http.StatusInternalServerError, "issue_lookup_failed")
	}
}
