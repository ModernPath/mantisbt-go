// Package compat provides config-gated legacy REST and SOAP compatibility
// adapters for inventoried integration consumers. It authenticates strictly
// via explicit Bearer tokens (*identity.TokenService) and never reads cookies
// or falls back to anonymous actors.
package compat

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const (
	restIssuesPath = "/api/rest/issues"
	restPrefix     = "/api/rest/issues/"
	soapPath       = "/api/soap/mantisconnect"
	maxCompatBytes = 16384
)

// Tokens authenticates explicit Bearer credentials.
type Tokens interface {
	Authenticate(ctx context.Context, value string) (identity.Principal, error)
}

// Scope authorizes token-scoped operations on a project.
type Scope interface {
	Authorize(ctx context.Context, token identity.Token, operation identity.Operation, projectID string) error
}

// IssueReader reads authorized issue details.
type IssueReader interface {
	ReadIssue(ctx context.Context, actor, issueID string) (issues.Details, error)
}

// IssueReporter creates authorized issues.
type IssueReporter interface {
	Submit(ctx context.Context, actor, submissionKey string, report issues.Report) (string, issues.Project, []issues.FieldError, error)
}

// QueueReader reads authorized issue lists.
type QueueReader interface {
	ReadQueue(ctx context.Context, req reporting.Request) (reporting.Queue, error)
}

// Config gates compatibility adapter routes by inventoried consumer name and sunset time.
// SR-396-0 (Decision 6a0b80df Option A)
type Config struct {
	Enabled    bool
	Consumers  map[string]time.Time
	WriteFence bool
	CohortGate func(actorID string) bool
}

// Server serves config-gated legacy REST and SOAP compatibility adapters.
type Server struct {
	tokens    Tokens
	scope     Scope
	reader    IssueReader
	reporter  IssueReporter
	queue     QueueReader
	authority string
	config    Config
	now       func() time.Time
}

func New(tokens Tokens, scope Scope, reader IssueReader, reporter IssueReporter, queue QueueReader, authority string, config Config, now func() time.Time) *Server {
	if now == nil {
		now = time.Now
	}
	return &Server{
		tokens:    tokens,
		scope:     scope,
		reader:    reader,
		reporter:  reporter,
		queue:     queue,
		authority: authority,
		config:    config,
		now:       now,
	}
}

// Mount intercepts /api/rest/issues* and /api/soap/mantisconnect before api.Mount.
// SR-396-0
func Mount(next http.Handler, compat *Server) http.Handler {
	if compat == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		if path == restIssuesPath || strings.HasPrefix(path, restPrefix) || path == soapPath {
			compat.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.TLS == nil || r.Host != s.authority {
		writeJSONError(w, http.StatusBadRequest, "Invalid request authority.")
		return
	}
	if !s.config.Enabled {
		writeJSONError(w, http.StatusNotFound, "Compatibility adapter is not enabled.")
		return
	}
	consumer := strings.TrimSpace(r.Header.Get("X-Mantis-Consumer"))
	if len(s.config.Consumers) > 0 {
		sunset, ok := s.config.Consumers[consumer]
		if !ok {
			writeJSONError(w, http.StatusNotFound, "Unknown compatibility consumer.")
			return
		}
		if !sunset.IsZero() && !s.now().Before(sunset) {
			writeJSONError(w, http.StatusGone, "Compatibility consumer support window has expired.")
			return
		}
	}

	rawToken, ok := bearer(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "Bearer authentication required.")
		return
	}
	if s.tokens == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Service unavailable.")
		return
	}
	principal, err := s.tokens.Authenticate(r.Context(), rawToken)
	switch {
	case errors.Is(err, identity.ErrUnauthenticated):
		writeJSONError(w, http.StatusUnauthorized, "Bearer authentication required.")
		return
	case errors.Is(err, identity.ErrAccountDisabled):
		writeJSONError(w, http.StatusForbidden, "Access denied.")
		return
	case err != nil:
		writeJSONError(w, http.StatusServiceUnavailable, "Service unavailable.")
		return
	}

	path := r.URL.EscapedPath()
	switch {
	case path == soapPath:
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed.")
			return
		}
		s.handleSOAP(w, r, principal)
	case path == restIssuesPath:
		switch r.Method {
		case http.MethodGet:
			s.handleRESTList(w, r, principal)
		case http.MethodPost:
			if s.config.WriteFence {
				writeJSONError(w, http.StatusServiceUnavailable, "Service is in cutover write-fence mode.")
				return
			}
			if s.config.CohortGate != nil && !s.config.CohortGate(principal.Token.OwnerID) {
				writeJSONError(w, http.StatusForbidden, "Pilot cutover read-only for non-cohort actor.")
				return
			}
			s.handleRESTCreate(w, r, principal)
		default:
			w.Header().Set("Allow", "GET, POST")
			writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed.")
		}
	case strings.HasPrefix(path, restPrefix):
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed.")
			return
		}
		issueID := strings.TrimPrefix(path, restPrefix)
		if issueID == "" || strings.Contains(issueID, "/") {
			writeJSONError(w, http.StatusNotFound, "Issue not found.")
			return
		}
		s.handleRESTRead(w, r, principal, issueID)
	default:
		writeJSONError(w, http.StatusNotFound, "Not found.")
	}
}

type restIssuePayload struct {
	ID          string `json:"id"`
	Summary     string `json:"summary"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Project     struct {
		ID   string `json:"id"`
		Name string `json:"name,omitempty"`
	} `json:"project"`
	Category struct {
		ID string `json:"id,omitempty"`
	} `json:"category,omitempty"`
}

func (s *Server) handleRESTList(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
	if s.queue == nil || s.scope == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Service unavailable.")
		return
	}
	projectID := strings.TrimSpace(r.URL.Query().Get("project_id"))
	if projectID != "" {
		if err := s.authorize(r.Context(), principal.Token, identity.OperationIssueRead, projectID); err != nil {
			writeScopeError(w, err)
			return
		}
	}
	page := int64(1)
	if rawPage := strings.TrimSpace(r.URL.Query().Get("page")); rawPage != "" {
		parsed, err := strconv.ParseInt(rawPage, 10, 64)
		if err != nil || parsed <= 0 {
			writeJSONError(w, http.StatusBadRequest, "Invalid page.")
			return
		}
		page = parsed
	}
	q, err := s.queue.ReadQueue(r.Context(), reporting.Request{
		Actor:   principal.Token.OwnerID,
		Project: projectID,
		Page:    page,
	})
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Service unavailable.")
		return
	}
	out := make([]restIssuePayload, 0, len(q.Rows))
	for _, row := range q.Rows {
		pid := projectID
		if pid == "" {
			pid = q.Project.ID
		}
		if pid != "" {
			if err := s.authorize(r.Context(), principal.Token, identity.OperationIssueRead, pid); err != nil {
				continue
			}
		}
		var item restIssuePayload
		item.ID = row.ID
		item.Summary = row.Summary
		item.Status = row.Status
		item.Project.ID = pid
		item.Project.Name = row.Project
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"issues": out})
}

func (s *Server) handleRESTRead(w http.ResponseWriter, r *http.Request, principal identity.Principal, issueID string) {
	if s.reader == nil || s.scope == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Service unavailable.")
		return
	}
	detail, err := s.reader.ReadIssue(r.Context(), principal.Token.OwnerID, issueID)
	if err != nil {
		if errors.Is(err, issues.ErrIssueUnavailable) {
			writeJSONError(w, http.StatusNotFound, "Issue not found.")
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "Service unavailable.")
		return
	}
	if err := s.authorize(r.Context(), principal.Token, identity.OperationIssueRead, detail.Project.ID); err != nil {
		writeScopeError(w, err)
		return
	}
	var item restIssuePayload
	item.ID = detail.ID
	item.Summary = detail.Summary
	item.Description = detail.Description
	item.Status = detail.Status
	item.Project.ID = detail.Project.ID
	item.Project.Name = detail.Project.Name
	writeJSON(w, http.StatusOK, map[string]any{"issues": []restIssuePayload{item}})
}

func (s *Server) handleRESTCreate(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
	if s.reporter == nil || s.scope == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Service unavailable.")
		return
	}
	body, ok := readBoundedBody(w, r)
	if !ok {
		return
	}
	var payload restIssuePayload
	if err := json.Unmarshal(body, &payload); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid JSON payload.")
		return
	}
	if err := s.authorize(r.Context(), principal.Token, identity.OperationIssueReport, payload.Project.ID); err != nil {
		writeScopeError(w, err)
		return
	}
	subKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if subKey == "" {
		subKey = "compat-rest-" + strconv.FormatInt(s.now().UnixNano(), 10)
	}
	issueID, proj, fieldErrs, err := s.reporter.Submit(r.Context(), principal.Token.OwnerID, subKey, issues.Report{
		Project:     payload.Project.ID,
		Category:    payload.Category.ID,
		Summary:     payload.Summary,
		Description: payload.Description,
	})
	if len(fieldErrs) > 0 {
		writeJSONError(w, http.StatusUnprocessableEntity, "Invalid issue fields.")
		return
	}
	if err != nil {
		if errors.Is(err, projects.ErrUnavailable) {
			writeJSONError(w, http.StatusNotFound, "Project not found.")
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "Service unavailable.")
		return
	}
	payload.ID = issueID
	payload.Status = "new"
	payload.Project.ID = proj.ID
	payload.Project.Name = proj.Name
	writeJSON(w, http.StatusCreated, map[string]any{"issue": payload})
}

type soapEnvelopeRequest struct {
	XMLName xml.Name `xml:"Envelope"`
	Body    struct {
		GetIssue *struct {
			IssueID string `xml:"issue_id"`
		} `xml:"mc_issue_get"`
	} `xml:"Body"`
}

type soapIssueResponse struct {
	XMLName xml.Name `xml:"Envelope"`
	Body    struct {
		Result struct {
			ID          string `xml:"id"`
			Summary     string `xml:"summary"`
			Description string `xml:"description"`
			Status      string `xml:"status"`
			ProjectID   string `xml:"project_id"`
		} `xml:"mc_issue_getResponse>return"`
	} `xml:"Body"`
}

func (s *Server) handleSOAP(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
	if s.reader == nil || s.scope == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Service unavailable.")
		return
	}
	body, ok := readBoundedBody(w, r)
	if !ok {
		return
	}
	var env soapEnvelopeRequest
	if err := xml.Unmarshal(body, &env); err != nil || env.Body.GetIssue == nil || strings.TrimSpace(env.Body.GetIssue.IssueID) == "" {
		writeJSONError(w, http.StatusBadRequest, "Invalid SOAP request.")
		return
	}
	detail, err := s.reader.ReadIssue(r.Context(), principal.Token.OwnerID, strings.TrimSpace(env.Body.GetIssue.IssueID))
	if err != nil {
		if errors.Is(err, issues.ErrIssueUnavailable) {
			writeJSONError(w, http.StatusNotFound, "Issue not found.")
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "Service unavailable.")
		return
	}
	if err := s.authorize(r.Context(), principal.Token, identity.OperationIssueRead, detail.Project.ID); err != nil {
		writeScopeError(w, err)
		return
	}
	var resp soapIssueResponse
	resp.Body.Result.ID = detail.ID
	resp.Body.Result.Summary = detail.Summary
	resp.Body.Result.Description = detail.Description
	resp.Body.Result.Status = detail.Status
	resp.Body.Result.ProjectID = detail.Project.ID
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = xml.NewEncoder(w).Encode(resp)
}

func (s *Server) authorize(ctx context.Context, token identity.Token, op identity.Operation, projectID string) error {
	return s.scope.Authorize(ctx, token, op, projectID)
}

func writeScopeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, projects.ErrUnavailable):
		writeJSONError(w, http.StatusNotFound, "Project not found.")
	case errors.Is(err, identity.ErrInsufficientScope):
		writeJSONError(w, http.StatusForbidden, "Insufficient token scope.")
	default:
		writeJSONError(w, http.StatusServiceUnavailable, "Service unavailable.")
	}
}

func readBoundedBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if r.Body == nil {
		return nil, true
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxCompatBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Unreadable body.")
		return nil, false
	}
	if len(data) > maxCompatBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "Request body too large.")
		return nil, false
	}
	return data, true
}

func bearer(r *http.Request) (string, bool) {
	raw := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(raw, "Bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(strings.TrimPrefix(raw, "Bearer "))
	return tok, tok != ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
