package web

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"unicode"

	"mantisbtmodern.local/pilot/internal/issues"
)

type IssueAttachmentReader interface {
	ReadAttachmentContent(ctx context.Context, actorID, issueID, attachmentID string) (issues.AttachmentContent, error)
}

func (s *Server) AttachRehearsalIssueAttachments(reader IssueAttachmentReader) {
	s.issueAttachments = reader
}

func attachmentResourceSegments(rawTarget, suffix string) (string, string, bool) {
	rawPath, _, _ := strings.Cut(rawTarget, "?")
	rawPath, ok := strings.CutSuffix(rawPath, suffix)
	if !ok {
		return "", "", false
	}
	issuePath, attachment, ok := strings.Cut(rawPath, "/attachments/")
	if !ok || attachment == "" || strings.Contains(attachment, "/") {
		return "", "", false
	}
	issue, ok := issueDetailSegment(issuePath)
	return issue, attachment, ok
}

func (s *Server) rehearsalIssueAttachment(w http.ResponseWriter, r *http.Request, issue, attachment string) {
	actor, ok := s.sessions.Actor(requestSession(r))
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	if !issues.ValidID(issue) || !issues.ValidID(attachment) {
		writeIssueError(w, http.StatusNotFound, "attachment_unavailable")
		return
	}
	file, err := s.issueAttachments.ReadAttachmentContent(r.Context(), actor, issue, attachment)
	switch {
	case errors.Is(err, issues.ErrAttachmentUnavailable):
		writeIssueError(w, http.StatusNotFound, "attachment_unavailable")
	case err != nil:
		writeIssueError(w, http.StatusInternalServerError, "attachment_read_failed")
	default:
		w.Header().Set("Content-Type", downloadMediaType(file.MediaType))
		w.Header().Set("Content-Disposition", downloadDisposition(file.Name))
		w.Header().Set("Content-Length", strconv.Itoa(len(file.Bytes)))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(file.Bytes)
	}
}

func downloadDisposition(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(path.Base(strings.ReplaceAll(name, `\`, "/")))
	if name == "" || name == "." || name == ".." || name == "/" {
		name = "attachment"
	}
	return mime.FormatMediaType("attachment", map[string]string{"filename": name})
}

func downloadMediaType(value string) string {
	const binary = "application/octet-stream"
	value, _, err := mime.ParseMediaType(value)
	topLevel, subtype, _ := strings.Cut(value, "/")
	if err != nil || topLevel == "" || subtype == "" || strings.Contains(value, "*") || strings.HasSuffix(subtype, "+xml") {
		return binary
	}
	switch subtype {
	case "html", "xml", "javascript", "ecmascript":
		return binary
	default:
		return value
	}
}
