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

const issueMoveProofHeader = "X-Issue-Move-Proof"
const maxIssueMoveBytes = issues.NoteFormScalarBytes

type issueMoveHandler struct {
	writer issues.IssueMover
	secret [32]byte
}

func (s *Server) AttachIssueMove(writer issues.IssueMover) error {
	if writer == nil {
		return errors.New("issue move service is missing")
	}
	handler := &issueMoveHandler{writer: writer}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.issueMove = handler
	return nil
}

func issueMovePath(issueID string) string {
	return issueDetailPath + issueID + "/moves"
}

func issueMoveSegment(rawTarget string) (string, bool) {
	path, _, _ := strings.Cut(rawTarget, "?")
	parent, move := strings.CutSuffix(path, "/moves")
	issueID, inside := issueDetailSegment(parent)
	return issueID, move && inside
}

func (h *issueMoveHandler) proof(actor, session, issueID string, revision int64) string {
	scope, _ := json.Marshal([5]string{"workspace.issue.move", actor, session, issueMovePath(issueID), strconv.FormatInt(revision, 10)})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) moveIssue(w http.ResponseWriter, r *http.Request, issueID string) {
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
	handler := s.issueMove
	if handler == nil || !issues.ValidID(issueID) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		writeIssueError(w, http.StatusForbidden, "invalid_origin")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_issue_move")
		return
	}
	draft, status := readIssueMove(w, r, issueID)
	if status != 0 {
		writeIssueError(w, status, "invalid_issue_move")
		return
	}
	proofs := r.Header.Values(issueMoveProofHeader)
	if len(proofs) != 1 || !equalSignature(proofs[0], handler.proof(actor, session, issueID, draft.Revision)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	draft, err := draft.Normalize()
	if err != nil {
		writeIssueMoveError(w, err)
		return
	}
	result, err := handler.writer.MoveIssue(r.Context(), actor, draft)
	if err != nil {
		writeIssueMoveError(w, err)
		return
	}
	if result == (issues.IssueMoveResult{}) {
		// The command committed, but current destination read admission failed.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if result.IssueID != draft.IssueID || result.ProjectID != draft.DestinationID || result.Revision <= draft.Revision {
		writeIssueError(w, http.StatusInternalServerError, "issue_move_failed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		IssueID   string `json:"issue_id"`
		ProjectID string `json:"project_id"`
		Revision  int64  `json:"revision"`
		Location  string `json:"location"`
	}{result.IssueID, result.ProjectID, result.Revision,
		queueURL(reporting.Request{Project: result.ProjectID}, 0, result.IssueID) + "#issue-inspector"})
}

func readIssueMove(w http.ResponseWriter, r *http.Request, issueID string) (issues.IssueMoveDraft, int) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "application/json" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		return issues.IssueMoveDraft{}, http.StatusUnsupportedMediaType
	}
	if r.Body == nil {
		return issues.IssueMoveDraft{}, http.StatusBadRequest
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxIssueMoveBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return issues.IssueMoveDraft{}, http.StatusRequestEntityTooLarge
	}
	if err != nil || !utf8.Valid(body) {
		return issues.IssueMoveDraft{}, http.StatusBadRequest
	}
	draft, ok := decodeIssueMove(body, issueID)
	if !ok {
		return issues.IssueMoveDraft{}, http.StatusBadRequest
	}
	return draft, 0
}

func decodeIssueMove(body []byte, issueID string) (issues.IssueMoveDraft, bool) {
	var draft issues.IssueMoveDraft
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
		case "destination_project_id":
			if draft.DestinationID != "" || !validIssuePatchString(value) ||
				json.Unmarshal(value, &draft.DestinationID) != nil || !issues.ValidID(draft.DestinationID) {
				return draft, false
			}
		case "note":
			var note string
			if draft.Note != nil || !validIssuePatchString(value) || json.Unmarshal(value, &note) != nil {
				return draft, false
			}
			draft.Note = &note
		default:
			return draft, false
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || draft.Revision == 0 || draft.DestinationID == "" {
		return draft, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return draft, false
	}
	draft.IssueID = issueID
	return draft, true
}

func writeIssueMoveError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
	case errors.Is(err, issues.ErrIssueMoveForbidden), errors.Is(err, issues.ErrNoteForbidden), errors.Is(err, issues.ErrNoteReadOnly):
		writeIssueError(w, http.StatusForbidden, "issue_move_forbidden")
	case errors.Is(err, issues.ErrIssueMoveStale):
		writeIssueError(w, http.StatusConflict, "issue_revision_stale")
	case errors.Is(err, issues.ErrInvalidIssueMove), errors.Is(err, issues.ErrInvalidNote):
		writeIssueError(w, http.StatusUnprocessableEntity, "invalid_issue_move")
	case errors.Is(err, issues.ErrIssueMoveMapping):
		writeIssueError(w, http.StatusUnprocessableEntity, "issue_move_mapping_unavailable")
	case errors.Is(err, issues.ErrIssueMoveUnavailable):
		writeIssueError(w, http.StatusServiceUnavailable, "issue_move_unavailable")
	default:
		writeIssueError(w, http.StatusInternalServerError, "issue_move_failed")
	}
}
