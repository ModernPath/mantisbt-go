package web

import (
	"bytes"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/formatting"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

func TestRehearsalWorkspaceFormatting(t *testing.T) {
	queue := reporting.Queue{
		Details: &issues.Details{
			ID: noteEditIssue, Summary: "**Literal summary**",
			Description:      "**Formatted description**\n\nSecond paragraph.\n\nhttps://example.invalid/path",
			StepsToReproduce: "*Formatted steps*", AdditionalInformation: "**Formatted additional**",
		},
		Conversation: &issues.ImportedConversation{Notes: []issues.Note{
			{ID: noteEditNote, Body: "**Formatted note**"},
		}},
	}
	render := func(context *formatting.Context) string {
		t.Helper()
		queue.Formatting = context
		var response bytes.Buffer
		if err := workspaceTemplate.Execute(&response, workspaceViewFrom(queue, reporting.Request{}, "Reporter", false, true)); err != nil {
			t.Fatal(err)
		}
		return response.String()
	}
	for _, context := range []*formatting.Context{nil, {}} {
		plain := render(context)
		expectWorkspaceText(t, plain, "data-issue-description")
		expectWorkspaceText(t, plain, "**Formatted description**\n\nSecond paragraph.")
		expectWorkspaceText(t, plain, "**Formatted note**")
		if strings.Contains(plain, "<strong>Formatted note</strong>") {
			t.Fatal("inactive profile formatted note text")
		}
	}
	links := render(&formatting.Context{AutoLinks: true})
	expectWorkspaceText(t, links, `data-issue-description style="white-space:pre-wrap"`)
	expectWorkspaceText(t, links, `href="https://example.invalid/path"`)
	expectWorkspaceText(t, links, "**Formatted description**\n\nSecond paragraph.")
	markdown := render(&formatting.Context{Markdown: true})
	for _, fragment := range []string{
		`data-issue-description`, `<strong>Formatted description</strong>`, `<p>Second paragraph.</p>`,
		`data-issue-steps`, `<em>Formatted steps</em>`,
		`data-issue-additional`, `<strong>Formatted additional</strong>`,
		`data-imported-note-body`, `<strong>Formatted note</strong>`,
		`<h2>**Literal summary**</h2>`,
	} {
		expectWorkspaceText(t, markdown, fragment)
	}
}

func TestRehearsalProtectedRevisionFormatting(t *testing.T) {
	series := issues.NoteRevisionSeries{
		IssueID: noteEditIssue, NoteID: noteEditNote, ProjectID: pilotProject, SelectedVersion: 3,
		Revisions: []issues.NoteRevision{{
			Version: 3, Editor: "**Literal editor**", Before: "\n**Previous**\r\nLast", After: "*Next*",
		}},
	}
	render := func(context *formatting.Context) string {
		t.Helper()
		series.Formatting = context
		var response bytes.Buffer
		if err := noteRevisionsTemplate.Execute(&response, revisionPageFrom(series)); err != nil {
			t.Fatal(err)
		}
		return response.String()
	}
	plain := render(nil)
	expectWorkspaceText(t, plain, "<pre data-note-revision-before>\n\n**Previous**&#13;\nLast")
	expectWorkspaceText(t, plain, `<pre data-note-revision-after>`)
	markdown := render(&formatting.Context{Markdown: true})
	for _, fragment := range []string{
		`<div data-note-revision-before`, `<strong>Previous</strong>`,
		`<div data-note-revision-after`, `<em>Next</em>`, `**Literal editor**`,
	} {
		expectWorkspaceText(t, markdown, fragment)
	}
	if strings.Contains(markdown, "<pre data-note-revision-before>") {
		t.Fatal("block formatting was nested in a preformatted element")
	}
}
