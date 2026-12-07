package issues

import (
	"errors"
	"testing"
)

func TestAttachmentRemovalVersionContract(t *testing.T) {
	for _, c := range []struct {
		draft AttachmentRemovalDraft
		state AttachmentRemovalState
		want  error
	}{
		{draft: AttachmentRemovalDraft{ExpectedNoteVersion: -1}, want: ErrInvalidAttachmentRemoval},
		{draft: AttachmentRemovalDraft{ExpectedNoteVersion: 1}, want: ErrInvalidAttachmentRemoval},
		{draft: AttachmentRemovalDraft{ExpectedNoteVersion: 0}},
		{draft: AttachmentRemovalDraft{ExpectedNoteVersion: 0}, state: AttachmentRemovalState{NoteID: "note", NoteVersion: 2}, want: ErrNoteStale},
		{draft: AttachmentRemovalDraft{ExpectedNoteVersion: 1}, state: AttachmentRemovalState{NoteID: "note", NoteVersion: 2}, want: ErrNoteStale},
		{draft: AttachmentRemovalDraft{ExpectedNoteVersion: 2}, state: AttachmentRemovalState{NoteID: "note", NoteVersion: 2}},
	} {
		if err := c.draft.CheckVersion(c.state); !errors.Is(err, c.want) {
			t.Fatalf("draft %+v and state %+v returned %v, want %v", c.draft, c.state, err, c.want)
		}
	}
}
