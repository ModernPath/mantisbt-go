package issues

import "context"

type NoteDeleteState struct {
	ProjectID string
	Version   int64
}

type NoteDeleteDraft struct {
	IssueID, NoteID string
	Version         int64
}

type NoteDeleter interface {
	ReadNoteDelete(ctx context.Context, actor, issueID, noteID string) (NoteDeleteState, error)
	DeleteNote(ctx context.Context, actor string, draft NoteDeleteDraft) (NoteDeleteState, error)
}
