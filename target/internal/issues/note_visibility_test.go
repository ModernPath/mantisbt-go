package issues

import (
	"errors"
	"testing"
)

func TestNoteVisibilityDraftValidation(t *testing.T) {
	for _, visibility := range []string{"private", "public"} {
		draft := NoteVisibilityDraft{Visibility: visibility, ExpectedVersion: 1}
		if err := draft.Validate(); err != nil {
			t.Fatalf("valid visibility %q rejected: %v", visibility, err)
		}
	}
	for _, draft := range []NoteVisibilityDraft{
		{Visibility: "", ExpectedVersion: 1},
		{Visibility: "Private", ExpectedVersion: 1},
		{Visibility: "public ", ExpectedVersion: 1},
		{Visibility: "private", ExpectedVersion: 0},
		{Visibility: "public", ExpectedVersion: -1},
	} {
		if err := draft.Validate(); !errors.Is(err, ErrInvalidNote) {
			t.Fatalf("invalid draft %#v accepted: %v", draft, err)
		}
	}
}
