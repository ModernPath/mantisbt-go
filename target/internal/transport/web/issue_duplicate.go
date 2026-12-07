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

const issueDuplicateProofHeader = "X-Issue-Duplicate-Proof"
const maxIssueDuplicateBytes = 4 << 10

type issueDuplicateHandler struct {
	writer issues.IssueDuplicateWriter
	secret [32]byte
}

func (s *Server) AttachIssueDuplicate(writer issues.IssueDuplicateWriter) error {
	if writer == nil {
		return errors.New("issue duplicate service is missing")
	}
	handler := &issueDuplicateHandler{writer: writer}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.issueDuplicate = handler
	return nil
}

func issueDuplicatePath(issueID string) string {
	return issueDetailPath + issueID + "/duplicate"
}

func issueDuplicateSegment(rawTarget string) (string, bool) {
	path, _, _ := strings.Cut(rawTarget, "?")
	parent, duplicate := strings.CutSuffix(path, "/duplicate")
	issueID, inside := issueDetailSegment(parent)
	return issueID, duplicate && inside
}

func (h *issueDuplicateHandler) proof(actor, session, issueID string, revision int64) string {
	scope, _ := json.Marshal([5]string{"workspace.issue.duplicate", actor, session, issueDuplicatePath(issueID), strconv.FormatInt(revision, 10)})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) resolveIssueDuplicate(w http.ResponseWriter, r *http.Request, issueID string) {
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
	handler := s.issueDuplicate
	if handler == nil || !issues.ValidID(issueID) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		writeIssueError(w, http.StatusForbidden, "invalid_origin")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_issue_duplicate")
		return
	}
	draft, status := readIssueDuplicate(w, r, issueID)
	if status != 0 {
		writeIssueError(w, status, "invalid_issue_duplicate")
		return
	}
	proofs := r.Header.Values(issueDuplicateProofHeader)
	if len(proofs) != 1 || !equalSignature(proofs[0], handler.proof(actor, session, issueID, draft.Revision)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if draft.IssueID == draft.OriginalID {
		writeIssueLifecycleError(w, issues.ErrInvalidLifecycleAction)
		return
	}
	result, err := handler.writer.ResolveDuplicate(r.Context(), actor, draft)
	if errors.Is(err, issues.ErrRelationshipForbidden) {
		err = issues.ErrLifecycleForbidden
	}
	if err != nil || !issues.ValidID(result.ProjectID) || result.Revision <= draft.Revision ||
		result.Transition.Status <= 0 || result.Transition.Resolution <= 0 {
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

func readIssueDuplicate(w http.ResponseWriter, r *http.Request, issueID string) (issues.IssueDuplicateDraft, int) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "application/json" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		return issues.IssueDuplicateDraft{}, http.StatusUnsupportedMediaType
	}
	if r.Body == nil {
		return issues.IssueDuplicateDraft{}, http.StatusBadRequest
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxIssueDuplicateBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return issues.IssueDuplicateDraft{}, http.StatusRequestEntityTooLarge
	}
	if err != nil || !utf8.Valid(body) {
		return issues.IssueDuplicateDraft{}, http.StatusBadRequest
	}
	draft, ok := decodeIssueDuplicate(body, issueID)
	if !ok {
		return issues.IssueDuplicateDraft{}, http.StatusBadRequest
	}
	return draft, 0
}

func decodeIssueDuplicate(body []byte, issueID string) (issues.IssueDuplicateDraft, bool) {
	var draft issues.IssueDuplicateDraft
	decoder := json.NewDecoder(bytes.NewReader(body))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return draft, false
	}
	for decoder.More() {
		member, err := decoder.Token()
		field, ok := member.(string)
		if err != nil || !ok {
			return draft, false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return draft, false
		}
		switch field {
		case "revision":
			revision, err := strconv.ParseInt(string(value), 10, 64)
			if draft.Revision != 0 || err != nil || revision < 1 || strconv.FormatInt(revision, 10) != string(value) {
				return draft, false
			}
			draft.Revision = revision
		case "original_id":
			if draft.OriginalID != "" || !validIssuePatchString(value) ||
				json.Unmarshal(value, &draft.OriginalID) != nil || !issues.ValidID(draft.OriginalID) {
				return draft, false
			}
		default:
			return draft, false
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || draft.Revision == 0 || draft.OriginalID == "" {
		return draft, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return draft, false
	}
	draft.IssueID = issueID
	return draft, true
}
