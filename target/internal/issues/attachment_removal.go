package issues

import (
	"errors"
	"fmt"
)

var (
	ErrInvalidAttachmentRemoval   = errors.New("invalid attachment removal")
	ErrAttachmentRemovalForbidden = errors.New("attachment removal forbidden")
	ErrAttachmentRemovalReadOnly  = fmt.Errorf("%w: issue is read-only", ErrAttachmentRemovalForbidden)
)

type AttachmentRemovalState struct {
	IssueID      string
	ProjectID    string
	AttachmentID string
	NoteID       string
	Filename     string
	NoteVersion  int64
}

type AttachmentRemovalDraft struct {
	IssueID             string
	AttachmentID        string
	ExpectedNoteVersion int64
}

// CheckVersion requires zero for an issue file and the observed version for a note file.
func (draft AttachmentRemovalDraft) CheckVersion(state AttachmentRemovalState) error {
	if draft.ExpectedNoteVersion < 0 || (state.NoteID == "" && draft.ExpectedNoteVersion != 0) {
		return ErrInvalidAttachmentRemoval
	}
	if state.NoteID != "" && state.NoteVersion != draft.ExpectedNoteVersion {
		return ErrNoteStale
	}
	return nil
}
