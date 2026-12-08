package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
)

type IssueReporter interface {
	Submit(ctx context.Context, actor, submissionKey string, report issues.Report) (string, issues.Project, []issues.FieldError, error)
}

type IssueReader interface {
	GetIssue(ctx context.Context, actorID, issueID string) (issues.Details, error)
}

type IssueUpdater interface {
	ReadIssue(ctx context.Context, actor, issueID string) (issues.Details, error)
	EditIssueConditional(ctx context.Context, actor string, draft issues.IssueEditDraft, precheck func(issues.Details) error) (issues.IssueEditResult, error)
}

// AttachIssues registers the native issue creation and read routes (Epic 966).
func (s *Server) AttachIssues(reporting IssueReporter, reading IssueReader) {
	if reporting != nil {
		s.Handle(http.MethodPost, "/api/v1/issues", func(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
			s.createIssue(w, r, principal, reporting, reading)
		})
	}
	if reading != nil {
		read := func(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
			s.readIssue(w, r, principal, reading)
		}
		s.Handle(http.MethodGet, "/api/v1/issues/{id}", read)
		s.Handle(http.MethodHead, "/api/v1/issues/{id}", read)
	}
}

// AttachIssueUpdater registers the native conditional issue update route (Epic 942).
func (s *Server) AttachIssueUpdater(updating IssueUpdater) {
	if updating == nil {
		return
	}
	s.Handle(http.MethodPatch, "/api/v1/issues/{id}", func(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
		s.updateIssue(w, r, principal, updating)
	})
}

type issueRef struct {
	ID string `json:"id"`
}

type createIssueBody struct {
	Project               *issueRef `json:"project"`
	Category              *issueRef `json:"category"`
	Summary               string    `json:"summary"`
	Description           string    `json:"description"`
	StepsToReproduce      string    `json:"steps_to_reproduce"`
	AdditionalInformation string    `json:"additional_information"`
}

type fieldValidationError struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type createIssueResponse struct {
	Receipt string          `json:"receipt"`
	Issue   *issues.Details `json:"issue,omitempty"`
}

func (s *Server) createIssue(w http.ResponseWriter, r *http.Request, principal identity.Principal, reporting IssueReporter, reading IssueReader) {
	key, ok := readIdempotencyKey(r)
	if !ok {
		WriteError(w, r, http.StatusBadRequest, "validation_failed", "Valid Idempotency-Key header required.", nil)
		return
	}
	body, ok := readCreateIssueBody(w, r)
	if !ok {
		return
	}
	var projectID, categoryID string
	if body.Project != nil {
		projectID = body.Project.ID
	}
	if body.Category != nil {
		categoryID = body.Category.ID
	}
	if !s.Authorize(r.Context(), w, principal, identity.OperationIssueReport, projectID) {
		return
	}

	report := issues.Report{
		Project:     projectID,
		Category:    categoryID,
		Summary:     body.Summary,
		Description: body.Description,
		Steps:       body.StepsToReproduce,
		Additional:  body.AdditionalInformation,
	}
	issueID, _, fieldErrors, err := reporting.Submit(r.Context(), principal.Token.OwnerID, "native:"+key, report)
	if len(fieldErrors) > 0 {
		fields := make([]fieldValidationError, len(fieldErrors))
		for i, f := range fieldErrors {
			fields[i] = fieldValidationError{Field: f.Field, Code: f.Code, Message: f.Message}
		}
		WriteError(w, r, http.StatusUnprocessableEntity, "validation_failed", "Issue report validation failed.", fields)
		return
	}
	if err != nil {
		switch {
		case errors.Is(err, issues.ErrSubmissionConflict):
			WriteError(w, r, http.StatusConflict, "conflict", "Idempotency-Key already used for a different report.", nil)
		case errors.Is(err, issues.ErrProjectUnavailable):
			WriteError(w, r, http.StatusNotFound, "not_found", "Project not found.", nil)
		default:
			WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		}
		return
	}

	response := createIssueResponse{
		Receipt: nativeIssueReceipt(principal.Token.OwnerID, projectID, key),
	}
	if reading != nil && s.scope.Authorize(r.Context(), principal.Token, identity.OperationIssueRead, projectID) == nil {
		if details, err := reading.GetIssue(r.Context(), principal.Token.OwnerID, issueID); err == nil {
			response.Issue = &details
			w.Header().Set("Location", "/api/v1/issues/"+issueID)
		}
	}
	writeJSON(w, http.StatusCreated, response)
}

func readIdempotencyKey(r *http.Request) (string, bool) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) != 1 {
		return "", false
	}
	key := values[0]
	if len(key) < 1 || len(key) > 128 {
		return "", false
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x21 || key[i] > 0x7e {
			return "", false
		}
	}
	return key, true
}

func readCreateIssueBody(w http.ResponseWriter, r *http.Request) (createIssueBody, bool) {
	var body createIssueBody
	var raw []byte
	var err error
	if r.Body != nil {
		raw, err = io.ReadAll(io.LimitReader(r.Body, maxNativeBytes+1))
	}
	if err != nil || len(raw) > maxNativeBytes || len(bytes.TrimSpace(raw)) == 0 {
		WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid request body.", nil)
		return body, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid request body.", nil)
		return body, false
	}
	return body, true
}

func nativeIssueReceipt(actorID, projectID, key string) string {
	sum := sha256.Sum256([]byte(actorID + "\x00" + projectID + "\x00" + key))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func issueRepresentation(details issues.Details) ([]byte, string, string, error) {
	payload, err := json.Marshal(details)
	if err != nil {
		return nil, "", "", err
	}
	sum := sha256.Sum256(payload)
	tag := hex.EncodeToString(sum[:])
	return payload, tag, `"` + tag + `"`, nil
}

func (s *Server) readIssue(w http.ResponseWriter, r *http.Request, principal identity.Principal, reading IssueReader) {
	details, err := reading.GetIssue(r.Context(), principal.Token.OwnerID, r.PathValue("id"))
	if err != nil {
		if errors.Is(err, issues.ErrIssueUnavailable) {
			WriteError(w, r, http.StatusNotFound, "not_found", "Issue not found.", nil)
			return
		}
		WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		return
	}
	if !s.Authorize(r.Context(), w, principal, identity.OperationIssueRead, details.Project.ID) {
		return
	}
	payload, tag, etag, err := issueRepresentation(details)
	if err != nil {
		WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("ETag", etag)

	if matchesIfNoneMatch(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(payload)
	}
}

func matchesIfNoneMatch(headers []string, currentHex string) bool {
	for _, header := range headers {
		for _, raw := range strings.Split(header, ",") {
			candidate := strings.TrimSpace(raw)
			if candidate == "" {
				continue
			}
			if candidate == "*" {
				return true
			}
			candidate = strings.TrimPrefix(candidate, "W/")
			candidate = strings.TrimSpace(candidate)
			if len(candidate) >= 2 && candidate[0] == '"' && candidate[len(candidate)-1] == '"' {
				if candidate[1:len(candidate)-1] == currentHex {
					return true
				}
			}
		}
	}
	return false
}

type nativeIssuePatchBody struct {
	ID                    *string         `json:"id"`
	Summary               *string         `json:"summary"`
	Description           *string         `json:"description"`
	StepsToReproduce      *string         `json:"steps_to_reproduce"`
	AdditionalInformation *string         `json:"additional_information"`
	Priority              *int            `json:"priority"`
	Assignee              json.RawMessage `json:"assignee"`
}

func (s *Server) updateIssue(w http.ResponseWriter, r *http.Request, principal identity.Principal, updating IssueUpdater) {
	issueID := r.PathValue("id")
	details, err := updating.ReadIssue(r.Context(), principal.Token.OwnerID, issueID)
	if err != nil {
		if errors.Is(err, issues.ErrIssueUnavailable) {
			WriteError(w, r, http.StatusNotFound, "not_found", "Issue not found.", nil)
			return
		}
		WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		return
	}
	if !s.Authorize(r.Context(), w, principal, identity.OperationIssueRead, details.Project.ID) {
		return
	}
	if !s.Authorize(r.Context(), w, principal, identity.OperationIssueReport, details.Project.ID) {
		return
	}
	_, _, etag, err := issueRepresentation(details)
	if err != nil {
		WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		return
	}

	// Epic 942 N2: compare supplied If-Match literally before parsing JSON.
	ifMatch := r.Header.Values("If-Match")
	if len(ifMatch) > 0 {
		if len(ifMatch) != 1 || ifMatch[0] != etag {
			w.Header().Set("ETag", etag)
			WriteError(w, r, http.StatusPreconditionFailed, "conflict", "Precondition failed.", nil)
			return
		}
	}

	var raw []byte
	if r.Body != nil {
		raw, err = io.ReadAll(io.LimitReader(r.Body, maxNativeBytes+1))
	}
	if err != nil || len(raw) > maxNativeBytes || len(bytes.TrimSpace(raw)) == 0 {
		WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid request body.", nil)
		return
	}
	var body nativeIssuePatchBody
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid request body.", nil)
		return
	}
	if body.ID != nil && *body.ID != issueID {
		WriteError(w, r, http.StatusBadRequest, "validation_failed", "Issue ID mismatch.", nil)
		return
	}

	var assignee *string
	if len(body.Assignee) > 0 {
		trimmed := bytes.TrimSpace(body.Assignee)
		if bytes.Equal(trimmed, []byte("null")) {
			empty := ""
			assignee = &empty
		} else {
			var v string
			if err := json.Unmarshal(trimmed, &v); err != nil {
				WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid assignee.", nil)
				return
			}
			assignee = &v
		}
	}

	draft := issues.IssueEditDraft{
		IssueID:     issueID,
		Revision:    details.WriteRevision,
		Summary:     body.Summary,
		Description: body.Description,
		Steps:       body.StepsToReproduce,
		Additional:  body.AdditionalInformation,
		Priority:    body.Priority,
		Assignee:    assignee,
	}
	if err := draft.Validate(); err != nil {
		WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid issue patch.", nil)
		return
	}

	rawToken, _ := bearer(r)
	var errTokenRevoked = errors.New("token revoked")
	precheck := func(current issues.Details) error {
		if rawToken != "" && s.tokens != nil {
			fresh, authErr := s.tokens.Authenticate(r.Context(), rawToken)
			if authErr != nil {
				return errTokenRevoked
			}
			if s.scope.Authorize(r.Context(), fresh.Token, identity.OperationIssueRead, current.Project.ID) != nil ||
				s.scope.Authorize(r.Context(), fresh.Token, identity.OperationIssueReport, current.Project.ID) != nil {
				return issues.ErrIssueEditForbidden
			}
		}
		if len(ifMatch) == 1 {
			_, _, curETag, mErr := issueRepresentation(current)
			if mErr != nil {
				return mErr
			}
			if curETag != ifMatch[0] {
				return issues.ErrIssueEditStale
			}
		}
		return nil
	}

	if _, err := updating.EditIssueConditional(r.Context(), principal.Token.OwnerID, draft, precheck); err != nil {
		switch {
		case errors.Is(err, errTokenRevoked):
			w.Header().Set("WWW-Authenticate", "Bearer")
			WriteError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication required.", nil)
		case errors.Is(err, issues.ErrIssueUnavailable):
			WriteError(w, r, http.StatusNotFound, "not_found", "Issue not found.", nil)
		case errors.Is(err, issues.ErrIssueEditStale):
			if current, readErr := updating.ReadIssue(r.Context(), principal.Token.OwnerID, issueID); readErr == nil &&
				s.scope.Authorize(r.Context(), principal.Token, identity.OperationIssueRead, current.Project.ID) == nil {
				if _, _, curETag, mErr := issueRepresentation(current); mErr == nil {
					w.Header().Set("ETag", curETag)
				}
			}
			WriteError(w, r, http.StatusPreconditionFailed, "conflict", "Issue changed concurrently.", nil)
		case errors.Is(err, issues.ErrIssueEditForbidden):
			WriteError(w, r, http.StatusForbidden, "insufficient_scope", "Forbidden.", nil)
		case errors.Is(err, issues.ErrInvalidIssueEdit), errors.Is(err, issues.ErrIssueHandlerUnavailable):
			WriteError(w, r, http.StatusUnprocessableEntity, "validation_failed", "Issue patch rejected.", nil)
		default:
			WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		}
		return
	}

	updated, err := updating.ReadIssue(r.Context(), principal.Token.OwnerID, issueID)
	if err != nil {
		WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		return
	}
	if !s.Authorize(r.Context(), w, principal, identity.OperationIssueRead, updated.Project.ID) {
		return
	}
	payload, _, newETag, err := issueRepresentation(updated)
	if err != nil {
		WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("ETag", newETag)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}
