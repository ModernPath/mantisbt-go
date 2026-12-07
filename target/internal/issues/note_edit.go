package issues

import "errors"

var ErrNoteStale = errors.New("note version has changed")

type NoteEditDraft struct {
	IssueID         string
	NoteID          string
	Body            string
	ExpectedVersion int64
}

type NoteEditState struct {
	IssueID   string
	ProjectID string
	NoteID    string
	Body      string
	Version   int64
	Changed   bool
}

// Normalize applies the same text rules as creation and requires an observed version.
func (draft NoteEditDraft) Normalize() (NoteEditDraft, error) {
	body, err := normalizeNoteBody(draft.Body)
	if err != nil || draft.ExpectedVersion < 1 {
		return NoteEditDraft{}, ErrInvalidNote
	}
	draft.Body = body
	return draft, nil
}
