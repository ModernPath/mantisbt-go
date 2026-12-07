package issues

import (
	"context"
	"errors"
	"time"
)

var (
	ErrAttachmentRemovalForbidden = errors.New("attachment removal forbidden")
	ErrAttachmentRemovalStale     = errors.New("attachment removal confirmation stale")
)

type AttachmentRemovalScope struct {
	ProjectID, NoteID, FileIdentity string
	StatusGeneration, NoteVersion   int64
}

type AttachmentRemovalState struct {
	Scope    AttachmentRemovalScope
	Filename string
}

type AttachmentRemovalProof struct {
	Scope     AttachmentRemovalScope
	ExpiresAt time.Time
}

type AttachmentRemover interface {
	ReadAttachmentRemoval(context.Context, string, string, string) (AttachmentRemovalState, error)
	RemoveAttachment(context.Context, string, string, string, *AttachmentRemovalProof) (AttachmentRemovalState, error)
}
