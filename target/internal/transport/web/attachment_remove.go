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
	"strings"
	"time"

	"mantisbtmodern.local/pilot/internal/issues"
)

const attachmentRemovalLifetime = 5 * time.Minute
const attachmentConfirmationHeader = "X-Mantis-Attachment-Confirmation"

var attachmentRemovalTemplate = template.Must(template.New("attachment-remove").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Remove attachment · MantisBT</title></head>
<body><main><h1 id="attachment-remove-heading">Remove attachment</h1>
<p id="attachment-remove-context">Remove {{.Filename}} from this issue?</p>
<form id="attachment-remove-form" action="{{.Action}}" method="post" aria-labelledby="attachment-remove-heading" aria-describedby="attachment-remove-context">
<input type="hidden" name="confirmation" value="{{.Confirmation}}">
<button type="submit">Remove attachment</button>
<a href="{{.Cancel}}">Cancel</a>
</form></main></body></html>`))

type attachmentRemovalHandler struct {
	service issues.AttachmentRemover
	secret  [32]byte
	now     func() time.Time
}

func (s *Server) AttachAttachmentRemoval(service issues.AttachmentRemover) error {
	handler := &attachmentRemovalHandler{service: service, now: time.Now}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.attachmentRemoval = handler
	return nil
}

func attachmentRemovalSegments(rawTarget string) (issue, file, action string, found bool) {
	path, _, _ := strings.Cut(rawTarget, "?")
	prefix, inside := strings.CutPrefix(path, issueDetailPath)
	issue, remainder, split := strings.Cut(prefix, "/attachments/")
	file, action, _ = strings.Cut(remainder, "/")
	if strings.HasSuffix(remainder, "/") || (action != "" && action != "remove" && action != "removal-confirmation") {
		return "", "", "", false
	}
	return issue, file, action, inside && split && issue != "" && file != "" && !strings.Contains(issue, "/")
}

func attachmentRemovalPath(issue, file string) string {
	return issueDetailPath + issue + "/attachments/" + file
}

func (h *attachmentRemovalHandler) signature(actor, session, issue, file, payload string) string {
	scope, _ := json.Marshal([6]string{"workspace.attachment-remove", actor, session, issue, file, payload})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (h *attachmentRemovalHandler) signProof(actor, session, issue, file string, proof issues.AttachmentRemovalProof) string {
	raw, _ := json.Marshal(proof)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + h.signature(actor, session, issue, file, payload)
}

func (h *attachmentRemovalHandler) verifyProof(actor, session, issue, file, token string) *issues.AttachmentRemovalProof {
	payload, signature, found := strings.Cut(token, ".")
	if !found || len(token) > 2048 || !equalSignature(signature, h.signature(actor, session, issue, file, payload)) {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	var proof issues.AttachmentRemovalProof
	if err != nil || json.Unmarshal(raw, &proof) != nil {
		return nil
	}
	return &proof
}

func (s *Server) removeIssueAttachment(w http.ResponseWriter, r *http.Request, issue, file, action string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	switch {
	case action == "removal-confirmation" && r.Method != http.MethodGet:
		methodNotAllowed(w, "GET")
		return
	case action == "remove" && r.Method != http.MethodGet && r.Method != http.MethodPost:
		methodNotAllowed(w, "GET, POST")
		return
	case action == "" && r.Method != http.MethodDelete:
		methodNotAllowed(w, "DELETE")
		return
	}
	if s.attachmentRemoval == nil || !issues.ValidID(issue) || !issues.ValidID(file) {
		writeAttachmentRemovalError(w, issues.ErrAttachmentUnavailable)
		return
	}
	h := s.attachmentRemoval
	if r.Method == http.MethodGet {
		state, err := h.service.ReadAttachmentRemoval(r.Context(), actor, issue, file)
		if err != nil {
			writeAttachmentRemovalError(w, err)
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			writeAttachmentRemovalError(w, issues.ErrAttachmentRemovalForbidden)
			return
		}
		proof := issues.AttachmentRemovalProof{Scope: state.Scope, ExpiresAt: h.now().UTC().Add(attachmentRemovalLifetime)}
		token := h.signProof(actor, session, issue, file, proof)
		if action == "removal-confirmation" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(struct {
				Confirmation string    `json:"confirmation"`
				ExpiresAt    time.Time `json:"expires_at"`
			}{Confirmation: token, ExpiresAt: proof.ExpiresAt})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = attachmentRemovalTemplate.Execute(w, struct{ Action, Cancel, Filename, Confirmation string }{
			Action: attachmentRemovalPath(issue, file) + "/remove", Cancel: noteEditReturn(state.Scope.ProjectID, issue),
			Filename: state.Filename, Confirmation: token,
		})
		return
	}

	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin || r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusForbidden, "origin_rejected")
		return
	}
	token := attachmentRemovalToken(w, r)
	proof := h.verifyProof(actor, session, issue, file, token)
	if proof == nil {
		writeIssueError(w, http.StatusForbidden, "csrf_rejected")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if !s.allowMutation(w, actor) {
		return
	}
	state, err := h.service.RemoveAttachment(r.Context(), actor, issue, file, proof)
	if err != nil {
		writeAttachmentRemovalError(w, err)
		return
	}
	if r.Method == http.MethodPost {
		http.Redirect(w, r, noteEditReturn(state.Scope.ProjectID, issue), http.StatusSeeOther)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func attachmentRemovalToken(w http.ResponseWriter, r *http.Request) string {
	headers := r.Header.Values(attachmentConfirmationHeader)
	if r.Method == http.MethodDelete {
		if len(headers) == 1 && r.ContentLength == 0 {
			return headers[0]
		}
		return ""
	}
	if len(headers) != 0 || len(r.Header.Values("Content-Type")) != 1 || r.Body == nil {
		return ""
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/x-www-form-urlencoded" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		return ""
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	form, parseErr := url.ParseQuery(string(body))
	if err != nil || parseErr != nil || len(form) != 1 || len(form["confirmation"]) != 1 {
		return ""
	}
	return form.Get("confirmation")
}

func writeAttachmentRemovalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, issues.ErrAttachmentUnavailable):
		writeIssueError(w, http.StatusNotFound, "attachment_unavailable")
	case errors.Is(err, issues.ErrAttachmentRemovalForbidden):
		writeIssueError(w, http.StatusForbidden, "attachment_removal_forbidden")
	case errors.Is(err, issues.ErrAttachmentRemovalStale):
		writeIssueError(w, http.StatusConflict, "attachment_confirmation_stale")
	default:
		writeIssueError(w, http.StatusInternalServerError, "attachment_removal_failed")
	}
}
