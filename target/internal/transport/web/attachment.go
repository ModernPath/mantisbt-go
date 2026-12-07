package web

import (
	"errors"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"mantisbtmodern.local/pilot/internal/issues"
)

func (s *Server) AttachAttachmentReader(reader issues.AttachmentReader) {
	s.attachmentReader = reader
}

func attachmentContentSegments(rawTarget string) (issueID, attachmentID string, found bool) {
	rawPath, _, _ := strings.Cut(rawTarget, "?")
	remainder, prefixed := strings.CutPrefix(rawPath, issueDetailPath)
	if !prefixed {
		return "", "", false
	}
	segments := strings.SplitN(remainder, "/", 5)
	if len(segments) != 4 || segments[1] != "attachments" || segments[3] != "content" {
		return "", "", false
	}
	return segments[0], segments[2], true
}

// SR-337: authenticate the exact request before resolving the file or emitting its metadata.
func (s *Server) attachmentContent(w http.ResponseWriter, r *http.Request, issueID, attachmentID string) {
	actor, ok := s.sessions.Actor(requestSession(r))
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	if s.attachmentReader == nil || !issues.ValidID(issueID) || !issues.ValidID(attachmentID) {
		writeIssueError(w, http.StatusNotFound, "attachment_unavailable")
		return
	}
	content, err := s.attachmentReader.ReadAttachment(r.Context(), actor, issueID, attachmentID)
	switch {
	case errors.Is(err, issues.ErrAttachmentUnavailable):
		writeIssueError(w, http.StatusNotFound, "attachment_unavailable")
	case err != nil:
		writeIssueError(w, http.StatusInternalServerError, "attachment_read_failed")
	default:
		headers := w.Header()
		headers.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{
			"filename": attachmentFilename(content.Filename),
		}))
		headers.Set("Content-Type", attachmentMediaType(content.MediaType))
		headers.Set("Content-Length", strconv.Itoa(len(content.Bytes)))
		headers.Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(content.Bytes)
	}
}

func attachmentFilename(value string) string {
	if !utf8.ValidString(value) {
		return "attachment"
	}
	basename := path.Base(strings.ReplaceAll(value, "\\", "/"))
	basename = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == ':' {
			return -1
		}
		return r
	}, basename)
	basename = strings.TrimSpace(basename)
	if basename == "" || basename == "." || basename == ".." || basename == "/" {
		return "attachment"
	}
	return basename
}

func attachmentMediaType(value string) string {
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil || mediaType != value || !strings.Contains(mediaType, "/") || strings.Contains(mediaType, "*") {
		return "application/octet-stream"
	}
	return mediaType
}
