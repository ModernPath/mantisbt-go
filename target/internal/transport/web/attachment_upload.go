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
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

type attachmentUploadHandler struct {
	service issues.AttachmentUploader
	secret  [32]byte
}

func (s *Server) AttachAttachmentUpload(service issues.AttachmentUploader) error {
	handler := &attachmentUploadHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.attachmentUpload = handler
	return nil
}

func attachmentUploadSegment(rawTarget string) (string, bool) {
	rawPath, _, _ := strings.Cut(rawTarget, "?")
	prefix, inside := strings.CutPrefix(rawPath, issueDetailPath)
	issue, suffix := strings.CutSuffix(prefix, "/attachments")
	return issue, inside && suffix && issue != "" && !strings.Contains(issue, "/")
}

func (h *attachmentUploadHandler) sign(purpose, actor, session, issue, note, key string) string {
	scope, _ := json.Marshal([7]string{"workspace.attachment-upload", purpose, actor, session, issue, note, key})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) uploadIssueAttachments(w http.ResponseWriter, r *http.Request, issue string) {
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
	if s.attachmentUpload == nil || !issues.ValidID(issue) {
		writeIssueError(w, http.StatusNotFound, "attachment_unavailable")
		return
	}
	h := s.attachmentUpload
	if r.Method == http.MethodGet {
		h.prepareForm(w, r, actor, session, issue)
		return
	}
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		writeIssueError(w, http.StatusForbidden, "invalid_origin")
		return
	}
	if !s.allowMutation(w, actor) {
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_attachment_upload")
		return
	}
	boundary, ok := attachmentMultipartBoundary(r)
	if !ok {
		writeIssueError(w, http.StatusUnsupportedMediaType, "unsupported_form")
		return
	}
	limits, err := h.service.AttachmentUploadLimits(r.Context(), actor, issue, "")
	if err != nil {
		writeAttachmentUploadError(w, err)
		return
	}
	if r.ContentLength > limits.BodyBytes {
		writeAttachmentUploadError(w, issues.ErrAttachmentUploadTooLarge)
		return
	}
	form, draft, status := readAttachmentUploadForm(w, r, boundary, limits)
	if status != 0 {
		writeIssueError(w, status, "invalid_attachment_upload")
		return
	}
	draft.IssueID = issue
	if draft.NoteID != "" && !issues.ValidID(draft.NoteID) {
		writeIssueError(w, http.StatusNotFound, "attachment_unavailable")
		return
	}
	key, signature, present := strings.Cut(form["submission_key"], ".")
	if !present || !signatureValue(key) ||
		!equalSignature(form["form_token"], h.sign("form", actor, session, issue, draft.NoteID, key)) ||
		!equalSignature(signature, h.sign("submission", actor, session, issue, draft.NoteID, key)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if activeActor, active := s.sessions.Actor(session); !active || activeActor != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	draft.SubmissionKey = key
	result, err := h.service.UploadAttachments(r.Context(), actor, draft)
	if err != nil {
		writeAttachmentUploadError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(result)
}

func (h *attachmentUploadHandler) prepareForm(w http.ResponseWriter, r *http.Request, actor, session, issue string) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query) > 1 || (len(query) == 1 && len(query["note_id"]) != 1) || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_attachment_upload")
		return
	}
	note := query.Get("note_id")
	if len(query) > 0 && !issues.ValidID(note) {
		writeIssueError(w, http.StatusNotFound, "attachment_unavailable")
		return
	}
	limits, err := h.service.AttachmentUploadLimits(r.Context(), actor, issue, note)
	if err != nil {
		writeAttachmentUploadError(w, err)
		return
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		writeAttachmentUploadError(w, err)
		return
	}
	key := base64.RawURLEncoding.EncodeToString(nonce[:])
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		NoteID        string                        `json:"note_id,omitempty"`
		FormToken     string                        `json:"form_token"`
		SubmissionKey string                        `json:"submission_key"`
		Limits        issues.AttachmentUploadLimits `json:"limits"`
	}{note, h.sign("form", actor, session, issue, note, key), key + "." + h.sign("submission", actor, session, issue, note, key), limits})
}

func attachmentMultipartBoundary(r *http.Request) (string, bool) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	boundary := params["boundary"]
	if len(r.Header.Values("Content-Type")) != 1 || err != nil || mediaType != "multipart/form-data" || len(params) != 1 || boundary == "" {
		return "", false
	}
	return boundary, multipart.NewWriter(io.Discard).SetBoundary(boundary) == nil
}

func readAttachmentUploadForm(w http.ResponseWriter, r *http.Request, boundary string, limits issues.AttachmentUploadLimits) (map[string]string, issues.AttachmentUploadDraft, int) {
	var draft issues.AttachmentUploadDraft
	if r.Body == nil {
		return nil, draft, http.StatusBadRequest
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limits.BodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, draft, http.StatusRequestEntityTooLarge
		}
		return nil, draft, http.StatusBadRequest
	}
	if status := attachmentFramingStatus(body, boundary, limits.Files+3); status != 0 {
		return nil, draft, status
	}
	draft.EnvelopeBytes = int64(len(body))
	form := make(map[string]string, 3)
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, draft, http.StatusBadRequest
		}
		name, filename, file, ok := attachmentPartDisposition(part)
		if !ok {
			return nil, draft, http.StatusBadRequest
		}
		if name == "files" {
			if !file {
				return nil, draft, http.StatusBadRequest
			}
			if len(draft.Files) >= limits.Files {
				return nil, draft, http.StatusRequestEntityTooLarge
			}
			data, err := io.ReadAll(io.LimitReader(part, limits.FileBytes+1))
			if err != nil {
				return nil, draft, http.StatusBadRequest
			}
			if int64(len(data)) > limits.FileBytes {
				return nil, draft, http.StatusRequestEntityTooLarge
			}
			draft.Files = append(draft.Files, issues.IncomingAttachment{Filename: filename, Bytes: data})
			continue
		}
		if _, duplicate := form[name]; duplicate || file || (name != "note_id" && name != "form_token" && name != "submission_key") {
			return nil, draft, http.StatusBadRequest
		}
		const scalarLimit = issues.AttachmentUploadScalarBytes / 3
		data, err := io.ReadAll(io.LimitReader(part, scalarLimit+1))
		if err != nil {
			return nil, draft, http.StatusBadRequest
		}
		if len(data) > scalarLimit {
			return nil, draft, http.StatusRequestEntityTooLarge
		}
		form[name] = string(data)
	}
	draft.NoteID = form["note_id"]
	return form, draft, 0
}

func attachmentPartDisposition(part *multipart.Part) (string, string, bool, bool) {
	for key, values := range part.Header {
		if len(values) != 1 || (key != "Content-Disposition" && key != "Content-Type") {
			return "", "", false, false
		}
	}
	if declared := part.Header.Get("Content-Type"); declared != "" {
		mediaType, _, err := mime.ParseMediaType(declared)
		if err != nil || strings.HasPrefix(mediaType, "multipart/") {
			return "", "", false, false
		}
	}
	disposition := part.Header.Get("Content-Disposition")
	kind, params, err := mime.ParseMediaType(disposition)
	name := params["name"]
	filename, isFile := params["filename"]
	if err != nil || kind != "form-data" || name == "" || len(params) > 2 || (len(params) == 2 && !isFile) ||
		!attachmentDispositionKeys(disposition, len(params)) {
		return "", "", false, false
	}
	return name, filename, isFile, true
}

// ParseMediaType accepts repeated equal values and extended parameter variants. This
// form accepts one literal name and at most one literal filename parameter.
func attachmentDispositionKeys(raw string, want int) bool {
	quoted, escaped := false, false
	fields := 0
	for i := 0; i < len(raw); i++ {
		switch {
		case escaped:
			escaped = false
		case quoted && raw[i] == '\\':
			escaped = true
		case raw[i] == '"':
			quoted = !quoted
		case !quoted && raw[i] == ';':
			name, _, ok := strings.Cut(raw[i+1:], "=")
			name = strings.TrimSpace(name)
			if !ok || (!strings.EqualFold(name, "name") && !strings.EqualFold(name, "filename")) {
				return false
			}
			fields++
		}
	}
	return fields == want
}

// Check raw framing before multipart.Reader unfolds headers, which would lose the wire size.
func attachmentFramingStatus(body []byte, boundary string, maxParts int) int {
	marker := []byte("--" + boundary)
	if !bytes.HasPrefix(body, marker) {
		return http.StatusBadRequest
	}
	rest := body[len(marker):]
	nextMarker := []byte("\r\n--" + boundary)
	for parts := 0; ; parts++ {
		if bytes.Equal(rest, []byte("--\r\n")) || bytes.Equal(rest, []byte("--")) {
			return 0
		}
		if !bytes.HasPrefix(rest, []byte("\r\n")) {
			return http.StatusBadRequest
		}
		if parts == maxParts {
			return http.StatusRequestEntityTooLarge
		}
		headerEnd := bytes.Index(rest[2:], []byte("\r\n\r\n"))
		if headerEnd < 0 {
			return http.StatusBadRequest
		}
		if headerEnd+len(marker)+8 > issues.AttachmentUploadPartBytes {
			return http.StatusRequestEntityTooLarge
		}
		rest = rest[2+headerEnd+4:]
		for {
			index := bytes.Index(rest, nextMarker)
			if index < 0 {
				return http.StatusBadRequest
			}
			rest = rest[index+len(nextMarker):]
			if bytes.HasPrefix(rest, []byte("\r\n")) || bytes.HasPrefix(rest, []byte("--")) {
				break
			}
		}
	}
}

func writeAttachmentUploadError(w http.ResponseWriter, err error) {
	status, code := http.StatusInternalServerError, "attachment_upload_failed"
	switch {
	case errors.Is(err, issues.ErrAttachmentUnavailable):
		status, code = http.StatusNotFound, "attachment_unavailable"
	case errors.Is(err, issues.ErrAttachmentUploadForbidden):
		status, code = http.StatusForbidden, "attachment_upload_forbidden"
	case errors.Is(err, issues.ErrAttachmentUploadConflict):
		status, code = http.StatusConflict, "attachment_upload_conflict"
	case errors.Is(err, issues.ErrAttachmentUploadTooLarge):
		status, code = http.StatusRequestEntityTooLarge, "attachment_upload_too_large"
	case errors.Is(err, issues.ErrInvalidAttachmentUpload):
		status, code = http.StatusUnprocessableEntity, "invalid_attachment_upload"
	}
	writeIssueError(w, status, code)
}
