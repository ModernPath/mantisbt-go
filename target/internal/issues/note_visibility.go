package issues

type NoteVisibilityDraft struct {
	IssueID         string
	NoteID          string
	Visibility      string
	ExpectedVersion int64
}

type NoteVisibilityState struct {
	IssueID    string
	ProjectID  string
	NoteID     string
	Visibility string
	Version    int64
	Changed    bool
}

func (draft NoteVisibilityDraft) Validate() error {
	if draft.ExpectedVersion < 1 || !validNoteVisibility(draft.Visibility) {
		return ErrInvalidNote
	}
	return nil
}

func validNoteVisibility(visibility string) bool {
	return visibility == "public" || visibility == "private"
}
