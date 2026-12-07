package issues

import (
	"errors"
	"strings"
	"testing"
)

func TestNoteEditDraftNormalization(t *testing.T) {
	draft := NoteEditDraft{IssueID: "parent", NoteID: "note", Body: "\n café\nbody \t", ExpectedVersion: 3}
	got, err := draft.Normalize()
	if err != nil || got.IssueID != draft.IssueID || got.NoteID != draft.NoteID || got.ExpectedVersion != 3 || got.Body != "café\nbody" {
		t.Fatalf("normalized draft = %#v, %v", got, err)
	}
	for _, version := range []int64{0, -1} {
		invalid := draft
		invalid.ExpectedVersion = version
		if _, err := invalid.Normalize(); !errors.Is(err, ErrInvalidNote) {
			t.Fatalf("invalid expected version %d = %v", version, err)
		}
	}
	for _, body := range []string{" \u00a0\n", "bad\x00body", string([]byte{0xff}), strings.Repeat("é", 65536)} {
		invalid := draft
		invalid.Body = body
		if _, err := invalid.Normalize(); !errors.Is(err, ErrInvalidNote) {
			t.Fatalf("invalid body accepted: %v", err)
		}
	}
	draft.Body = strings.Repeat("é", 65535)
	if got, err := draft.Normalize(); err != nil || got.Body != draft.Body {
		t.Fatalf("valid multibyte boundary rejected: %v", err)
	}
}
