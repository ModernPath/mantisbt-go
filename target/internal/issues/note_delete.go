package issues

type NoteDeleteDraft struct {
	IssueID         string
	NoteID          string
	ExpectedVersion int64
}

type NoteDeleteState struct {
	IssueID   string
	ProjectID string
	NoteID    string
	Version   int64
}

func (draft NoteDeleteDraft) Validate() error {
	if draft.ExpectedVersion < 1 {
		return ErrInvalidNote
	}
	return nil
}
