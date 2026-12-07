package web

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

func TestImportedInspectorConversation(t *testing.T) {
	const issueID = "402a653f-6881-527c-82f6-a4cb3d977bf7"
	const noteID = "29c8cd96-af88-55cf-bc8e-fd4f9815a062"
	const issueFile = "39ea5d7d-51fc-53a8-a461-15ee6b05d12e"
	const noteFile = "5fbae394-d482-5b8d-96e7-0e18ea789ea0"
	const undisplayedNote = "39be5e1c-1d52-5e6a-a252-11e1b8a38144"
	created := time.Date(2025, time.January, 1, 0, 1, 0, 0, time.UTC)
	details := &issues.Details{ID: issueID, Summary: "Rehearsal issue"}
	metadata := issues.ImportedConversation{
		Notes: []issues.Note{{
			ID: noteID, Author: "Reporter <One>", Body: "A <b>literal</b> note",
			CreatedAt: created, UpdatedAt: created.Add(12 * time.Second),
		}},
		Attachments: []issues.ImportedAttachment{
			{ID: issueFile, Name: "issue file.txt", ByteCount: 123},
			{ID: noteFile, Name: "note <file>.txt", NoteID: noteID, ByteCount: 7},
			{ID: "aecdcca2-b75b-5e29-b1ff-743a28d24d68", Name: "Unexpected orphan", NoteID: undisplayedNote},
			{ID: "../noncanonical", Name: "Unexpected unsafe link"},
		},
	}

	render := func(queue reporting.Queue) string {
		t.Helper()
		var output bytes.Buffer
		if err := workspaceTemplate.Execute(&output, workspaceViewFrom(queue, reporting.Request{}, "Reporter", false, true)); err != nil {
			t.Fatal(err)
		}
		return output.String()
	}

	queue := reporting.Queue{Details: details, Conversation: &metadata}
	page := render(queue)
	for _, fragment := range []string{
		`id="imported-conversation"`, `<h3 id="imported-conversation-heading">Conversation</h3>`,
		`data-imported-note-id="` + noteID + `"`, `Reporter &lt;One&gt;`, `A &lt;b&gt;literal&lt;/b&gt; note`,
		`data-imported-note-created datetime="2025-01-01T00:01:00Z"`,
		`data-imported-note-updated datetime="2025-01-01T00:01:12Z"`,
		`aria-label="Note attachments"`, `data-imported-file-id="` + noteFile + `" aria-label="note &lt;file&gt;.txt"`,
		issueDetailPath + issueID + "/attachments/" + issueFile + "/content",
		issueDetailPath + issueID + "/attachments/" + noteFile + "/content",
		`id="imported-issue-attachments"`,
	} {
		if !strings.Contains(page, fragment) {
			t.Errorf("workspace lacks %s", fragment)
		}
	}
	if strings.Contains(page, "<b>literal</b>") || strings.Contains(page, "Unexpected") {
		t.Fatal("workspace rendered markup or an attachment outside the displayed note")
	}

	queue.Conversation = &issues.ImportedConversation{}
	empty := render(queue)
	if !strings.Contains(empty, "No notes.") || !strings.Contains(empty, "No issue attachments.") {
		t.Fatal("workspace omitted the empty conversation state")
	}
	queue.Details = nil
	if strings.Contains(render(queue), `id="imported-conversation"`) {
		t.Fatal("workspace rendered conversation without an authorized issue projection")
	}
	queue.Details = details
	queue.Conversation = nil
	if strings.Contains(render(queue), `id="imported-conversation"`) {
		t.Fatal("workspace rendered conversation when flag data was absent")
	}
}
