package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mantisbtmodern.local/pilot/internal/formatting"
	"mantisbtmodern.local/pilot/internal/issues"
)

const noteRevisionsSuffix = "/revisions"

type RehearsalNoteRevisionReader interface {
	ReadNoteRevisions(context.Context, string, string, string, int64) (issues.NoteRevisionSeries, error)
}

type RehearsalNoteRevisionReadFunc func(context.Context, string, string, string, int64) (issues.NoteRevisionSeries, error)

func (read RehearsalNoteRevisionReadFunc) ReadNoteRevisions(ctx context.Context, actor, issue, note string, version int64) (issues.NoteRevisionSeries, error) {
	return read(ctx, actor, issue, note, version)
}

type noteRevisionPage struct {
	WorkspaceURL    string
	SelectedVersion int64
	Revisions       []noteRevisionPageEntry
	Formatting      *formatting.Context
}

type noteRevisionPageEntry struct {
	Version                   int64
	Editor, URL, ISO, Display string
	Before, After             []string
	BeforeText, AfterText     string
	Selected                  bool
}

var noteRevisionsTemplate = template.Must(template.New("note-revisions").
	Funcs(template.FuncMap{"renderRehearsalText": renderRehearsalText}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Note revisions · MantisBT</title>
<style>pre { white-space: pre-wrap; overflow-wrap: anywhere }</style></head>
<body><main id="note-revisions" data-note-selected-version="{{.SelectedVersion}}">
<h1>Note revisions</h1><p><a href="{{.WorkspaceURL}}">Back to issue</a></p>
<nav aria-label="Note revisions"><ul>
{{range .Revisions}}<li><a href="{{.URL}}"{{if .Selected}} aria-current="page"{{end}}>Revision {{.Version}}</a></li>{{end}}
</ul></nav>
{{range .Revisions}}<article data-note-revision-version="{{.Version}}"{{if .Selected}} data-note-revision-selected{{end}}>
<h2>Revision {{.Version}}</h2>
<p>Edited by <span data-note-revision-author>{{.Editor}}</span> · <time data-note-revision-created datetime="{{.ISO}}">{{.Display}}</time></p>
<h3>Before</h3>{{if $.Formatting}}<div data-note-revision-before{{if not $.Formatting.Markdown}} style="white-space:pre-wrap"{{end}}>{{renderRehearsalText .BeforeText $.Formatting}}</div>{{else}}<pre data-note-revision-before>
{{template "revision-plaintext" .Before}}</pre>{{end}}
<h3>After</h3>{{if $.Formatting}}<div data-note-revision-after{{if not $.Formatting.Markdown}} style="white-space:pre-wrap"{{end}}>{{renderRehearsalText .AfterText $.Formatting}}</div>{{else}}<pre data-note-revision-after>
{{template "revision-plaintext" .After}}</pre>{{end}}
</article>{{end}}
</main></body></html>
{{define "revision-plaintext"}}{{range $index, $piece := .}}{{if $index}}&#13;{{end}}{{$piece}}{{end}}{{end}}`))

func (s *Server) AttachRehearsalNoteRevisions(reader RehearsalNoteRevisionReader) {
	s.noteRevisions = reader
}

func noteRevisionsPath(issue, note string) string {
	return issueDetailPath + issue + issueNotesSuffix + "/" + note + noteRevisionsSuffix
}

func noteRevisionSelector(raw string) (int64, bool) {
	if raw == "" {
		return 0, true
	}
	value, found := strings.CutPrefix(raw, "revision=")
	version, err := strconv.ParseInt(value, 10, 64)
	return version, found && err == nil && version > 0 && strconv.FormatInt(version, 10) == value
}

func (s *Server) rehearsalNoteRevisions(w http.ResponseWriter, r *http.Request, issue, note string) {
	actor, ok := s.sessions.Actor(requestSession(r))
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	if !issues.ValidID(issue) || !issues.ValidID(note) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	version, ok := noteRevisionSelector(r.URL.RawQuery)
	if !ok || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_revision_selector")
		return
	}

	series, err := s.noteRevisions.ReadNoteRevisions(r.Context(), actor, issue, note, version)
	switch {
	case errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	case err != nil:
		writeIssueError(w, http.StatusInternalServerError, "note_revisions_failed")
		return
	case series.IssueID != issue || series.NoteID != note || series.SelectedVersion <= 0 ||
		(version != 0 && series.SelectedVersion != version):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	case !issues.ValidID(series.ProjectID):
		writeIssueError(w, http.StatusInternalServerError, "note_revisions_failed")
		return
	}

	page := revisionPageFrom(series)
	for _, revision := range page.Revisions {
		if revision.Selected {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = noteRevisionsTemplate.Execute(w, page)
			return
		}
	}
	writeIssueError(w, http.StatusNotFound, "issue_unavailable")
}

func revisionPageFrom(series issues.NoteRevisionSeries) noteRevisionPage {
	values := url.Values{"project": {series.ProjectID}, "issue": {series.IssueID}}
	page := noteRevisionPage{
		WorkspaceURL: workspacePath + "?" + values.Encode(), SelectedVersion: series.SelectedVersion,
		Formatting: activeTextFormatting(series.Formatting),
	}
	base := noteRevisionsPath(series.IssueID, series.NoteID)
	for _, revision := range series.Revisions {
		created := revision.CreatedAt.UTC()
		page.Revisions = append(page.Revisions, noteRevisionPageEntry{
			Version: revision.Version, Editor: revision.Editor,
			URL: base + "?revision=" + strconv.FormatInt(revision.Version, 10),
			ISO: created.Format(time.RFC3339), Display: created.Format("2006-01-02 15:04:05 UTC"),
			// The template puts escaped carriage returns back after the browser
			// normalizes source line endings. Its first preformatted newline is ignored.
			Before: strings.Split(revision.Before, "\r"), After: strings.Split(revision.After, "\r"),
			BeforeText: revision.Before, AfterText: revision.After,
			Selected: revision.Version == series.SelectedVersion,
		})
	}
	return page
}
