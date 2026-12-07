package web

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

//go:embed workspace.html
var workspaceHTML string

var workspaceTemplate = template.Must(template.New("workspace").
	Funcs(template.FuncMap{"renderRehearsalText": renderRehearsalText}).
	Parse(workspaceHTML + protectedHistory + "</body></html>"))

type WorkspaceFilterParser interface {
	Parse(context.Context, map[string][]string, *reporting.Request) error
}

func (s *Server) AttachQueue(reader reporting.Reader) { s.queue = reader }

func (s *Server) AttachQueueFilters(parser WorkspaceFilterParser, routes func(http.ResponseWriter, *http.Request) bool) {
	s.queueFilters = parser
	s.queueFilterRoutes = routes
}

// UR-271-0 and SR-328-0 preserve the workspace guard and its error precedence.
func (s *Server) workspace(w http.ResponseWriter, r *http.Request) {
	token := requestSession(r)
	actorID, authenticated := s.sessions.Actor(token)
	profile, found := s.sessions.Profile(actorID)
	if !authenticated || !found {
		http.Redirect(w, r, signInPath, http.StatusSeeOther)
		return
	}
	rawFields, validNames := workspaceQuery(r.URL.RawQuery)
	if !validNames {
		http.Error(w, "Invalid workspace query.", http.StatusBadRequest)
		return
	}

	req := reporting.Request{Actor: actorID, Session: token, RawQueryBytes: len(r.URL.RawQuery)}
	var project projects.Project
	if selected := rawFields["project"]; len(selected) != 0 {
		projectID, err := url.QueryUnescape(selected[0])
		if len(selected) != 1 || err != nil || !id.IsCanonical(projectID) || s.projects == nil {
			projectUnavailable(w)
			return
		}
		project, err = s.projects.Lookup(r.Context(), actorID, projectID)
		if err != nil {
			queueFailure(w, err)
			return
		}
		req.Project = projectID
	}
	if s.queueFilters != nil {
		if err := s.queueFilters.Parse(r.Context(), rawFields, &req); err != nil {
			queueFailure(w, err)
			return
		}
	} else if err := defaultView(rawFields, &req); err != nil {
		queueFailure(w, err)
		return
	}

	var valid bool
	req.Page, req.ExplicitPage, valid = workspacePage(rawFields["page"])
	if !valid {
		http.Error(w, "Invalid queue page.", http.StatusBadRequest)
		return
	}
	if raw := rawFields["issue"]; len(raw) == 1 {
		if issue, err := url.QueryUnescape(raw[0]); err == nil && id.IsCanonical(issue) {
			req.Issue = issue
		}
	}
	queue := reporting.Queue{Project: project, Page: req.Page, Settings: (reporting.Settings{}).Normalize()}
	if s.queue != nil {
		var err error
		queue, err = s.queue.ReadQueue(r.Context(), req)
		if err != nil {
			queueFailure(w, err)
			return
		}
	}
	name := profile.DisplayName
	if strings.TrimSpace(name) == "" {
		name = profile.Username
	}
	view := workspaceViewFrom(queue, req, name, s.reports != nil, len(rawFields["issue"]) > 0)
	if s.triageRuns != nil && queue.Details != nil && queue.Details.ID == req.Issue && id.IsCanonical(req.Issue) {
		view.TriageReview = s.triageRuns.form(r.Context(), actorID, token, req.Issue)
	}
	if s.relationships != nil && queue.Relationships != nil && queue.Details != nil &&
		queue.Details.ID == req.Issue && id.IsCanonical(req.Issue) {
		view.Relationships = s.relationships.panel(actorID, token, req.Issue, *queue.Relationships)
	}
	if s.attachmentRemove != nil && view.Conversation != nil && queue.Details != nil &&
		queue.Details.ID == req.Issue && id.IsCanonical(req.Issue) {
		view.Conversation.attachRemovalPaths(req.Issue)
	}
	if s.attachmentUpload != nil && queue.Details != nil && queue.Details.ID == req.Issue && id.IsCanonical(req.Issue) {
		view.AttachmentUploadURL = attachmentUploadPath(req.Issue, "")
	}
	if (s.noteEdit != nil || s.noteVisibility != nil || s.noteDelete != nil || s.noteRevisions != nil || s.attachmentUpload != nil) &&
		queue.Details != nil && view.Conversation != nil &&
		queue.Details.ID == req.Issue && id.IsCanonical(req.Issue) {
		if s.noteDelete != nil {
			view.Conversation.Deletions = queue.Conversation.Deletions
		}
		var changes map[string][]issues.ImportedVisibilityChange
		if s.noteVisibility != nil {
			changes = make(map[string][]issues.ImportedVisibilityChange)
			for _, change := range queue.Conversation.VisibilityChanges {
				changes[change.NoteID] = append(changes[change.NoteID], change)
			}
		}
		var revisionLinks map[string]bool
		if s.noteRevisions != nil {
			revisionLinks = make(map[string]bool, len(queue.Conversation.RevisionNoteIDs))
			for _, noteID := range queue.Conversation.RevisionNoteIDs {
				revisionLinks[noteID] = true
			}
		}
		for index := range view.Conversation.Notes {
			note := &view.Conversation.Notes[index]
			if !id.IsCanonical(note.ID) {
				continue
			}
			if s.attachmentUpload != nil {
				note.AttachmentUploadURL = attachmentUploadPath(req.Issue, note.ID)
			}
			if revisionLinks[note.ID] {
				note.RevisionsURL = noteRevisionsPath(req.Issue, note.ID)
			}
			if s.noteEdit != nil {
				note.EditURL = noteEditPath(req.Issue, note.ID)
			}
			if s.noteDelete != nil {
				note.DeleteURL = noteDeletePath(req.Issue, note.ID)
			}
			if s.noteVisibility != nil {
				note.VisibilityURL = noteVisibilityPath(req.Issue, note.ID)
				note.VisibilityChanges = changes[note.ID]
			}
		}
	}
	// Details authorize the Inspector. The write command decides whether the
	// current add-note, private-note and read-only policies permit submission.
	if s.noteCreate != nil && queue.Details != nil && queue.Details.ID == req.Issue && id.IsCanonical(req.Issue) {
		form, err := s.noteCreate.form(actorID, token, req.Issue)
		if err != nil {
			queueFailure(w, err)
			return
		}
		view.NoteCreate = form
	}
	if s.numericJump != nil {
		view.NumericJumpToken = s.numericJump.sign(actorID, token)
	}
	if s.reportContinuation != nil {
		view.ReportEntry = reportEntryURL(queue.Project.ID)
	}
	if s.compatibilityFilters != nil {
		if req.Compatibility == nil {
			req.Compatibility = queue.Compatibility
		}
		view.FilterPanel = s.compatibilityFilters.panel(req)
	}

	ids := orderedIssueIDs(queue.Rows)
	var cookie *http.Cookie
	var navErr error
	live := s.sessions.WithSession(token, func(binding identity.SessionBinding, now, expires time.Time) {
		if len(ids) == 0 {
			return
		}
		if queue.Details != nil {
			previous, next := s.navigation.resolve(navigationKey(r), binding, view.CurrentURL, req.Issue, ids, now)
			if previous != "" {
				view.PreviousIssue = queueURL(req, queue.Page, previous)
			}
			if next != "" {
				view.NextIssue = queueURL(req, queue.Page, next)
			}
		}
		cookie, navErr = s.navigation.save(binding, view.CurrentURL, ids, now, expires)
	})
	if !live {
		http.Redirect(w, r, signInPath, http.StatusSeeOther)
		return
	}
	var body bytes.Buffer
	if navErr != nil || workspaceTemplate.Execute(&body, view) != nil {
		queueFailure(w, errors.New("workspace presentation unavailable"))
		return
	}
	if cookie != nil {
		http.SetCookie(w, cookie)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(body.Bytes())
}

func queueFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, projects.ErrUnavailable):
		projectUnavailable(w)
	case errors.Is(err, reporting.ErrFilterUnavailable):
		http.Error(w, "Filter unavailable.", http.StatusNotFound)
	case errors.Is(err, reporting.ErrInvalidFilter):
		http.Error(w, "Invalid issue filter.", http.StatusBadRequest)
	default:
		http.Error(w, "Workspace unavailable.", http.StatusInternalServerError)
	}
}

func defaultView(fields map[string][]string, req *reporting.Request) error {
	if len(fields["view"]) == 0 && len(fields["filter"]) == 0 {
		return nil
	}
	if len(fields["view"]) != 1 || len(fields["q"]) != 0 || len(fields["status"]) != 0 {
		return reporting.ErrInvalidFilter
	}
	mode, err := url.QueryUnescape(fields["view"][0])
	if err != nil {
		return reporting.ErrInvalidFilter
	}
	switch mode {
	case "working":
		if len(fields["filter"]) != 0 {
			return reporting.ErrInvalidFilter
		}
		req.View = mode
		return nil
	case "temporary":
		if len(fields["filter"]) != 1 {
			return reporting.ErrInvalidFilter
		}
		key, err := url.QueryUnescape(fields["filter"][0])
		if err != nil || key == "" {
			return reporting.ErrInvalidFilter
		}
		return reporting.ErrFilterUnavailable
	default:
		return reporting.ErrInvalidFilter
	}
}

// UR-267-0: validate all names before the caller decodes any recognized value.
func workspaceQuery(raw string) (map[string][]string, bool) {
	fields := make(map[string][]string)
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		name, value, _ := strings.Cut(pair, "=")
		name, err := url.QueryUnescape(name)
		if err != nil || !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
			return nil, false
		}
		fields[name] = append(fields[name], value)
	}
	return fields, true
}

// SR-328-0: a supplied page must be a canonical positive int64 decimal.
func workspacePage(raw []string) (page int64, explicit, valid bool) {
	if len(raw) == 0 {
		return 1, false, true
	}
	if len(raw) != 1 {
		return 0, false, false
	}
	value, err := url.QueryUnescape(raw[0])
	if err != nil {
		return 0, false, false
	}
	page, err = strconv.ParseInt(value, 10, 64)
	return page, true, err == nil && page > 0 && value == strconv.FormatInt(page, 10)
}
