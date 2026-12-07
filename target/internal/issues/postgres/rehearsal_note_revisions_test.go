package postgres

import (
	"context"
	"errors"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

func TestNoteRevisionsRefuseInvalidScopeBeforeStorage(t *testing.T) {
	const issue = "30190000-0000-4000-8000-000000000033"
	const note = "30190000-0000-4000-8000-000000000034"
	reader := &IssueReader{}
	for _, c := range []struct {
		actor, issueID, noteID string
		version                int64
	}{
		{"", issue, note, 0},
		{"actor", "invalid", note, 0},
		{"actor", issue, "invalid", 0},
		{"actor", issue, note, -1},
	} {
		got, err := reader.ReadNoteRevisions(context.Background(), c.actor, c.issueID, c.noteID, c.version)
		if !errors.Is(err, issues.ErrIssueUnavailable) || got.NoteID != "" || len(got.Revisions) != 0 {
			t.Fatalf("unsafe scope %#v yielded %+v, %v", c, got, err)
		}
	}
}
