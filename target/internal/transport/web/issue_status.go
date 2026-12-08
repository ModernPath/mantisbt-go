package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const issueLifecycleProofHeader = "X-Issue-Lifecycle-Proof"
const maxIssueLifecycleBytes = 4 << 10

type issueLifecycleHandler struct {
	service issues.IssueLifecycleWriter
	secret  [32]byte
}

func (s *Server) AttachIssueLifecycle(service issues.IssueLifecycleWriter) error {
	if service == nil {
		return errors.New("issue lifecycle service is missing")
	}
	handler := &issueLifecycleHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.issueLifecycle = handler
	return nil
}

func (h *issueLifecycleHandler) proof(actor, session, issueID string, revision int64) string {
	scope, _ := json.Marshal([5]string{"workspace.issue.lifecycle", actor, session, issueID, strconv.FormatInt(revision, 10)})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func issueLifecycleSegment(rawTarget string) (string, bool) {
	path, _, _ := strings.Cut(rawTarget, "?")
	parent, present := strings.CutSuffix(path, "/status")
	issueID, inside := issueDetailSegment(parent)
	return issueID, present && inside
}

// Epic 943 S1 uses the ordinary protected workspace and current actor. Only the
// command receives an action, and it rechecks the issue's authority under lock.
func (s *Server) changeIssueLifecycle(w http.ResponseWriter, r *http.Request, issueID string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if r.Method != http.MethodPatch {
		methodNotAllowed(w, "PATCH")
		return
	}
	if s.issueLifecycle == nil || !issues.ValidID(issueID) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		writeIssueError(w, http.StatusForbidden, "invalid_origin")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_issue_lifecycle")
		return
	}
	draft, status := readIssueLifecycle(r, w, issueID)
	if status != 0 {
		writeIssueError(w, status, "invalid_issue_lifecycle")
		return
	}
	proofs := r.Header.Values(issueLifecycleProofHeader)
	if len(proofs) != 1 || !equalSignature(proofs[0], s.issueLifecycle.proof(actor, session, issueID, draft.Revision)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	result, err := s.issueLifecycle.service.ChangeIssueLifecycle(r.Context(), actor, draft)
	if err != nil || !issues.ValidID(result.ProjectID) || result.Revision < 1 || result.Transition.Status <= 0 || result.Transition.Resolution <= 0 {
		writeIssueLifecycleError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		ProjectID  string `json:"project_id"`
		Revision   int64  `json:"revision"`
		Status     int    `json:"status"`
		Resolution int    `json:"resolution"`
		Location   string `json:"location"`
	}{result.ProjectID, result.Revision, result.Transition.Status, result.Transition.Resolution,
		queueURL(reporting.Request{Project: result.ProjectID}, 0, issueID) + "#issue-inspector"})
}

func readIssueLifecycle(r *http.Request, w http.ResponseWriter, issueID string) (issues.IssueLifecycleDraft, int) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "application/json" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		return issues.IssueLifecycleDraft{}, http.StatusUnsupportedMediaType
	}
	if r.Body == nil {
		return issues.IssueLifecycleDraft{}, http.StatusBadRequest
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxIssueLifecycleBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return issues.IssueLifecycleDraft{}, http.StatusRequestEntityTooLarge
	}
	if err != nil || !utf8.Valid(body) {
		return issues.IssueLifecycleDraft{}, http.StatusBadRequest
	}
	draft, err := decodeIssueLifecycle(body, issueID)
	if err != nil {
		return issues.IssueLifecycleDraft{}, http.StatusBadRequest
	}
	return draft, 0
}

func decodeIssueLifecycle(body []byte, issueID string) (issues.IssueLifecycleDraft, error) {
	invalid := issues.ErrInvalidLifecycleAction
	decoder := json.NewDecoder(bytes.NewReader(body))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return issues.IssueLifecycleDraft{}, invalid
	}
	draft := issues.IssueLifecycleDraft{IssueID: issueID}
	seen := make(map[string]bool, 5)
	for decoder.More() {
		member, err := decoder.Token()
		field, isString := member.(string)
		if err != nil || !isString || seen[field] {
			return issues.IssueLifecycleDraft{}, invalid
		}
		seen[field] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return issues.IssueLifecycleDraft{}, invalid
		}
		switch field {
		case "action":
			if !validIssuePatchString(value) || json.Unmarshal(value, &draft.Request.Action) != nil {
				return issues.IssueLifecycleDraft{}, invalid
			}
			switch draft.Request.Action {
			case issues.ChangeStatus, issues.ResolveIssue, issues.CloseIssue, issues.ReopenIssue:
			default:
				return issues.IssueLifecycleDraft{}, invalid
			}
		case "handler":
			var handler string
			if !validIssuePatchString(value) || json.Unmarshal(value, &handler) != nil || !issues.ValidResolveHandler(handler) {
				return issues.IssueLifecycleDraft{}, invalid
			}
			draft.Request.Handler = &handler
		case "revision", "status", "resolution":
			bits := 32
			if field == "revision" {
				bits = 64
			}
			code, err := strconv.ParseInt(string(value), 10, bits)
			if err != nil || code <= 0 || strconv.FormatInt(code, 10) != string(value) {
				return issues.IssueLifecycleDraft{}, invalid
			}
			switch field {
			case "revision":
				draft.Revision = code
			case "status":
				status := int(code)
				draft.Request.Status = &status
			case "resolution":
				resolution := int(code)
				draft.Request.Resolution = &resolution
			}
		case "fields":
			fields, err := decodeIssueLifecycleFields(value)
			if err != nil {
				return issues.IssueLifecycleDraft{}, invalid
			}
			draft.Request.Fields = fields
		default:
			return issues.IssueLifecycleDraft{}, invalid
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || !seen["action"] || !seen["revision"] {
		return issues.IssueLifecycleDraft{}, invalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return issues.IssueLifecycleDraft{}, invalid
	}
	return draft, nil
}

func decodeIssueLifecycleFields(value json.RawMessage) (map[string]string, error) {
	fd := json.NewDecoder(bytes.NewReader(value))
	start, err := fd.Token()
	if err != nil || start != json.Delim('{') {
		return nil, issues.ErrInvalidLifecycleAction
	}
	fields := make(map[string]string)
	for fd.More() {
		keyTok, err := fd.Token()
		key, isString := keyTok.(string)
		if err != nil || !isString {
			return nil, issues.ErrInvalidLifecycleAction
		}
		if _, dup := fields[key]; dup {
			return nil, issues.ErrInvalidLifecycleAction
		}
		valTok, err := fd.Token()
		val, isString := valTok.(string)
		if err != nil || !isString {
			return nil, issues.ErrInvalidLifecycleAction
		}
		fields[key] = val
		if len(fields) > 64 {
			return nil, issues.ErrInvalidLifecycleAction
		}
	}
	end, err := fd.Token()
	if err != nil || end != json.Delim('}') {
		return nil, issues.ErrInvalidLifecycleAction
	}
	if _, err := fd.Token(); err != io.EOF {
		return nil, issues.ErrInvalidLifecycleAction
	}
	return fields, nil
}

func writeIssueLifecycleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
	case errors.Is(err, issues.ErrLifecycleForbidden):
		writeIssueError(w, http.StatusForbidden, "issue_lifecycle_forbidden")
	case errors.Is(err, issues.ErrIssueLifecycleStale):
		writeIssueError(w, http.StatusConflict, "issue_revision_stale")
	case errors.Is(err, issues.ErrInvalidLifecycleAction):
		writeIssueError(w, http.StatusUnprocessableEntity, "invalid_lifecycle_action")
	case errors.Is(err, issues.ErrLifecycleHandler):
		writeIssueError(w, http.StatusUnprocessableEntity, "lifecycle_handler_unavailable")
	case errors.Is(err, issues.ErrLifecycleFields):
		writeIssueError(w, http.StatusUnprocessableEntity, "lifecycle_fields_unavailable")
	case errors.Is(err, issues.ErrLifecycleDependencies):
		writeIssueError(w, http.StatusUnprocessableEntity, "lifecycle_dependencies_blocked")
	case errors.Is(err, issues.ErrLifecycleUnavailable):
		writeIssueError(w, http.StatusServiceUnavailable, "lifecycle_unavailable")
	default:
		writeIssueError(w, http.StatusInternalServerError, "issue_lifecycle_failed")
	}
}
