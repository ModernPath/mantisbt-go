package web

import (
	"context"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mantisbtmodern.local/pilot/internal/issues"
)

type RevisionStore interface {
	ListIssueFieldRevisions(ctx context.Context, actor, issueID, fieldKey string, beforeVersion int64, limit int) ([]issues.FieldRevision, error)
	ListNoteRevisions(ctx context.Context, actor, issueID, noteID string, beforeVersion int64, limit int) ([]issues.NoteRevision, error)
}

func (s *Server) AttachRevisions(revisions RevisionStore) { s.revisions = revisions }

func parseRevisionQuery(r *http.Request) (before, revision int64, limit int, ok bool) {
	q := r.URL.Query()
	for _, vals := range q {
		if len(vals) > 1 {
			return 0, 0, 0, false
		}
	}
	_, hasBefore := q["before"]
	if raw := q.Get("before"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			return 0, 0, 0, false
		}
		before = v
	}
	if raw, hasRevision := q["revision"]; hasRevision {
		if hasBefore || len(raw) == 0 || raw[0] == "" {
			return 0, 0, 0, false
		}
		v, err := strconv.ParseInt(raw[0], 10, 64)
		if err != nil || v <= 0 {
			return 0, 0, 0, false
		}
		revision = v
	}
	limit = 25
	if raw := q.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return 0, 0, 0, false
		}
		if v > 25 {
			v = 25
		}
		limit = v
	}
	return before, revision, limit, true
}

func writeRevisionError(w http.ResponseWriter, _ error) {
	http.Error(w, "Issue unavailable.", http.StatusNotFound)
}

func wantsRevisionHTML(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html") || r.URL.Query().Get("format") == "html"
}

func olderRevisionsURL(r *http.Request, field string, oldestVersion int64) string {
	q := r.URL.Query()
	q.Del("revision")
	q.Set("before", strconv.FormatInt(oldestVersion, 10))
	if field != "" {
		q.Set("field", field)
	}
	return r.URL.EscapedPath() + "?" + q.Encode()
}

func newestRevisionsURL(r *http.Request, field string) string {
	q := r.URL.Query()
	q.Del("before")
	q.Del("revision")
	if field != "" {
		q.Set("field", field)
	}
	if encoded := q.Encode(); encoded != "" {
		return r.URL.EscapedPath() + "?" + encoded
	}
	return r.URL.EscapedPath()
}

func revisionDisplayOptions(r *http.Request) (dateFormat, tz string) {
	q := r.URL.Query()
	dateFormat = q.Get("date_format")
	if dateFormat != "Y-m-d H:i" && dateFormat != "Y/m/d H:i" {
		dateFormat = "Y-m-d H:i"
	}
	tz = q.Get("tz")
	if tz == "" {
		tz = "UTC"
	}
	return dateFormat, tz
}

func renderRevisionTimeHTML(t *time.Time, dateFormat, tz string) string {
	formatted := html.EscapeString(issues.FormatRevisionTime(t, dateFormat, tz))
	if t == nil {
		return formatted
	}
	return `<time datetime="` + html.EscapeString(t.UTC().Format(time.RFC3339)) + `">` + formatted + `</time>`
}

func renderRevisionNavLinks(b *strings.Builder, r *http.Request, field string, before, oldestVersion int64, hasOlder bool) {
	if before > 0 {
		href := newestRevisionsURL(r, field)
		b.WriteString(`<p><a href="`)
		b.WriteString(html.EscapeString(href))
		b.WriteString(`">Newest revisions</a></p>`)
	}
	if hasOlder && oldestVersion > 0 {
		href := olderRevisionsURL(r, field, oldestVersion)
		b.WriteString(`<p><a href="`)
		b.WriteString(html.EscapeString(href))
		b.WriteString(`">Older revisions</a></p>`)
	}
}

func derefActor(actorID *string) string {
	if actorID == nil {
		return "Unavailable"
	}
	return *actorID
}

func writeRevisionHTML(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("<!doctype html><html><head><meta charset=\"utf-8\"><title>Revisions</title></head><body>" + body + "</body></html>"))
}

func renderFieldRevisionTable(b *strings.Builder, r *http.Request, field string, revs []issues.FieldRevision, before int64, hasOlder bool) {
	dateFormat, tz := revisionDisplayOptions(r)
	prof := issues.DefaultFormattingProfile()
	b.WriteString("<table><thead><tr><th>Version</th><th>Actor</th><th>Time</th><th>Provenance</th><th>Body</th></tr></thead><tbody>")
	for _, rev := range revs {
		b.WriteString("<tr><td>")
		b.WriteString(strconv.FormatInt(rev.Version, 10))
		b.WriteString("</td><td>")
		b.WriteString(html.EscapeString(derefActor(rev.ActorID)))
		b.WriteString("</td><td>")
		b.WriteString(renderRevisionTimeHTML(rev.OccurredAt, dateFormat, tz))
		b.WriteString("</td><td>")
		b.WriteString(html.EscapeString(rev.Provenance))
		b.WriteString("</td><td>")
		b.WriteString(issues.RenderIssueText(rev.Body, prof, nil))
		b.WriteString("</td></tr>")
	}
	b.WriteString("</tbody></table>")
	var oldestVersion int64
	if len(revs) > 0 {
		oldestVersion = revs[len(revs)-1].Version
	}
	renderRevisionNavLinks(b, r, field, before, oldestVersion, hasOlder)
}

func renderNoteRevisionTable(b *strings.Builder, r *http.Request, revs []issues.NoteRevision, before int64, hasOlder bool) {
	dateFormat, tz := revisionDisplayOptions(r)
	prof := issues.DefaultFormattingProfile()
	b.WriteString("<table><thead><tr><th>Version</th><th>Actor</th><th>Time</th><th>Previous Body</th><th>Body</th></tr></thead><tbody>")
	for _, rev := range revs {
		b.WriteString("<tr><td>")
		b.WriteString(strconv.FormatInt(rev.Version, 10))
		b.WriteString("</td><td>")
		b.WriteString(html.EscapeString(derefActor(rev.ActorID)))
		b.WriteString("</td><td>")
		b.WriteString(renderRevisionTimeHTML(rev.CreatedAt, dateFormat, tz))
		b.WriteString("</td><td>")
		b.WriteString(issues.RenderIssueText(rev.PreviousBody, prof, nil))
		b.WriteString("</td><td>")
		b.WriteString(issues.RenderIssueText(rev.Body, prof, nil))
		b.WriteString("</td></tr>")
	}
	b.WriteString("</tbody></table>")
	var oldestVersion int64
	if len(revs) > 0 {
		oldestVersion = revs[len(revs)-1].Version
	}
	renderRevisionNavLinks(b, r, "", before, oldestVersion, hasOlder)
}

func writeFieldRevisionResponse(w http.ResponseWriter, r *http.Request, field string, revs []issues.FieldRevision, before int64, hasOlder bool) {
	if wantsRevisionHTML(r) {
		var b strings.Builder
		renderFieldRevisionTable(&b, r, field, revs, before, hasOlder)
		writeRevisionHTML(w, b.String())
		return
	}
	writeWebJSON(w, http.StatusOK, map[string]any{"revisions": revs, "has_older": hasOlder})
}

func writeNoteRevisionResponse(w http.ResponseWriter, r *http.Request, revs []issues.NoteRevision, before int64, hasOlder bool) {
	if wantsRevisionHTML(r) {
		var b strings.Builder
		renderNoteRevisionTable(&b, r, revs, before, hasOlder)
		writeRevisionHTML(w, b.String())
		return
	}
	writeWebJSON(w, http.StatusOK, map[string]any{"revisions": revs, "has_older": hasOlder})
}

func (s *Server) handleRevisionRoute(w http.ResponseWriter, r *http.Request) bool {
	if s.revisions == nil || r.Method != http.MethodGet {
		return false
	}
	path := r.URL.EscapedPath()
	var rest string
	switch {
	case strings.HasPrefix(path, issueDetailPath) && strings.HasSuffix(path, "/revisions"):
		rest = strings.TrimSuffix(strings.TrimPrefix(path, issueDetailPath), "/revisions")
	case strings.HasPrefix(path, "/workspace/api/issues/") && strings.HasSuffix(path, "/revisions"):
		rest = strings.TrimSuffix(strings.TrimPrefix(path, "/workspace/api/issues/"), "/revisions")
	default:
		return false
	}
	actor, signedIn := s.sessions.Actor(requestSession(r))
	if !signedIn {
		http.Error(w, "Sign in required.", http.StatusUnauthorized)
		return true
	}
	before, revision, limit, ok := parseRevisionQuery(r)
	if !ok {
		http.Error(w, "Issue unavailable.", http.StatusNotFound)
		return true
	}
	if idx := strings.Index(rest, "/notes/"); idx > 0 {
		issueID := rest[:idx]
		noteID := rest[idx+len("/notes/"):]
		if revision > 0 {
			list, err := s.revisions.ListNoteRevisions(r.Context(), actor, issueID, noteID, revision+1, 1)
			if err != nil {
				writeRevisionError(w, err)
				return true
			}
			if len(list) == 0 || list[0].Version != revision {
				writeRevisionError(w, issues.ErrIssueUnavailable)
				return true
			}
			writeNoteRevisionResponse(w, r, list[:1], before, false)
			return true
		}
		list, err := s.revisions.ListNoteRevisions(r.Context(), actor, issueID, noteID, before, limit+1)
		if err != nil {
			writeRevisionError(w, err)
			return true
		}
		hasOlder := len(list) > limit
		if hasOlder {
			list = list[:limit]
		}
		writeNoteRevisionResponse(w, r, list, before, hasOlder)
		return true
	}
	field := r.URL.Query().Get("field")
	if field == "" {
		type fieldPage struct {
			name     string
			revs     []issues.FieldRevision
			hasOlder bool
		}
		overview := make(map[string]any, 3)
		pages := make([]fieldPage, 0, 3)
		for _, f := range []string{"description", "steps_to_reproduce", "additional_information"} {
			if revision > 0 {
				list, err := s.revisions.ListIssueFieldRevisions(r.Context(), actor, rest, f, revision+1, 1)
				if err != nil {
					writeRevisionError(w, err)
					return true
				}
				if len(list) > 0 && list[0].Version == revision {
					overview[f] = map[string]any{"revisions": list[:1], "has_older": false}
					pages = append(pages, fieldPage{name: f, revs: list[:1], hasOlder: false})
				}
				continue
			}
			list, err := s.revisions.ListIssueFieldRevisions(r.Context(), actor, rest, f, before, limit+1)
			if err != nil {
				writeRevisionError(w, err)
				return true
			}
			if len(list) == 0 {
				continue
			}
			hasOlder := len(list) > limit
			if hasOlder {
				list = list[:limit]
			}
			overview[f] = map[string]any{"revisions": list, "has_older": hasOlder}
			pages = append(pages, fieldPage{name: f, revs: list, hasOlder: hasOlder})
		}
		if revision > 0 && len(overview) == 0 {
			writeRevisionError(w, issues.ErrIssueUnavailable)
			return true
		}
		if wantsRevisionHTML(r) {
			var b strings.Builder
			for _, p := range pages {
				b.WriteString("<h2>")
				b.WriteString(html.EscapeString(p.name))
				b.WriteString("</h2>")
				renderFieldRevisionTable(&b, r, p.name, p.revs, before, p.hasOlder)
			}
			if len(pages) == 0 {
				b.WriteString("<p>No revisions.</p>")
				renderRevisionNavLinks(&b, r, "", before, 0, false)
			}
			writeRevisionHTML(w, b.String())
			return true
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"fields": overview})
		return true
	}
	if revision > 0 {
		list, err := s.revisions.ListIssueFieldRevisions(r.Context(), actor, rest, field, revision+1, 1)
		if err != nil {
			writeRevisionError(w, err)
			return true
		}
		if len(list) == 0 || list[0].Version != revision {
			writeRevisionError(w, issues.ErrIssueUnavailable)
			return true
		}
		writeFieldRevisionResponse(w, r, field, list[:1], before, false)
		return true
	}
	list, err := s.revisions.ListIssueFieldRevisions(r.Context(), actor, rest, field, before, limit+1)
	if err != nil {
		writeRevisionError(w, err)
		return true
	}
	hasOlder := len(list) > limit
	if hasOlder {
		list = list[:limit]
	}
	writeFieldRevisionResponse(w, r, field, list, before, hasOlder)
	return true
}
