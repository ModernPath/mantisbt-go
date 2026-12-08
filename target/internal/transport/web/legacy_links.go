package web

import (
	"context"
	"net/http"
	"strconv"
)

// LegacyLinkResolver resolves retained legacy MantisBT IDs to canonical UUIDs.
type LegacyLinkResolver interface {
	ResolveIssueID(ctx context.Context, legacyID int64) (string, error)
	ResolveProjectID(ctx context.Context, legacyID int64) (string, error)
	ResolveAttachment(ctx context.Context, legacyFileID int64) (issueID, attachmentID string, err error)
}

func (s *Server) AttachLegacyLinks(resolver LegacyLinkResolver) {
	s.legacyLinks = resolver
}

func (s *Server) legacyLink(w http.ResponseWriter, r *http.Request, path string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, "GET, HEAD")
		return
	}
	actor, ok := s.sessions.Actor(requestSession(r))
	if !ok {
		http.Redirect(w, r, signInPath, http.StatusSeeOther)
		return
	}
	if s.legacyLinks == nil {
		http.NotFound(w, r)
		return
	}

	q := r.URL.Query()
	switch path {
	case "/view.php", "/bug_view_page.php":
		param := "id"
		if path == "/bug_view_page.php" {
			param = "bug_id"
		}
		legacyID, ok := parsePositiveLegacyID(q.Get(param))
		if !ok || s.issueDetails == nil {
			http.NotFound(w, r)
			return
		}
		issueID, err := s.legacyLinks.ResolveIssueID(r.Context(), legacyID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if _, err := s.issueDetails.GetIssue(r.Context(), actor, issueID); err != nil {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/workspace?issue="+issueID, http.StatusSeeOther)

	case "/file_download.php":
		legacyID, ok := parsePositiveLegacyID(q.Get("file_id"))
		if !ok || s.attachmentReader == nil {
			http.NotFound(w, r)
			return
		}
		issueID, attID, err := s.legacyLinks.ResolveAttachment(r.Context(), legacyID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if _, err := s.attachmentReader.ReadAttachment(r.Context(), actor, issueID, attID); err != nil {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/workspace/api/issues/"+issueID+"/attachments/"+attID+"/content", http.StatusSeeOther)

	case "/view_all_bug_page.php":
		rawProj := q.Get("project_id")
		if rawProj == "" {
			http.Redirect(w, r, "/workspace", http.StatusSeeOther)
			return
		}
		legacyID, ok := parsePositiveLegacyID(rawProj)
		if !ok || s.projects == nil {
			http.NotFound(w, r)
			return
		}
		projectID, err := s.legacyLinks.ResolveProjectID(r.Context(), legacyID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if _, err := s.projects.Lookup(r.Context(), actor, projectID); err != nil {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/workspace?project="+projectID, http.StatusSeeOther)

	default:
		http.NotFound(w, r)
	}
}

func parsePositiveLegacyID(raw string) (int64, bool) {
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}
