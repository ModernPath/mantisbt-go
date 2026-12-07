package issues

import "context"

type NoteVisibilityState struct {
	ProjectID, Visibility string
	Version               int64
}

type NoteVisibilityDraft struct {
	IssueID, NoteID, Visibility string
	Version                     int64
}

func (draft NoteVisibilityDraft) Valid() bool {
	return draft.Version > 0 && (draft.Visibility == "public" || draft.Visibility == "private")
}

type NoteVisibilityWriter interface {
	ReadNoteVisibility(ctx context.Context, actor, issueID, noteID string) (NoteVisibilityState, error)
	ChangeNoteVisibility(ctx context.Context, actor string, draft NoteVisibilityDraft) (NoteVisibilityState, error)
}
