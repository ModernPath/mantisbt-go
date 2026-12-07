package issues

import (
	"errors"
	"testing"
)

func TestNoteDeleteDraftRequiresCurrentVersion(t *testing.T) {
	draft := NoteDeleteDraft{IssueID: "parent", NoteID: "note", ExpectedVersion: 1}
	if err := draft.Validate(); err != nil {
		t.Fatalf("positive version rejected: %v", err)
	}
	for _, version := range []int64{0, -1} {
		draft.ExpectedVersion = version
		if err := draft.Validate(); !errors.Is(err, ErrInvalidNote) {
			t.Fatalf("version %d accepted: %v", version, err)
		}
	}
}
