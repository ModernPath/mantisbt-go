package issues

import (
	"context"
	"errors"
)

var ErrAttachmentUnavailable = errors.New("attachment unavailable")

type AttachmentContent struct {
	Filename  string
	MediaType string
	Bytes     []byte
}

// AttachmentReader returns bytes authorized against the file's current owning issue and note.
type AttachmentReader interface {
	ReadAttachment(ctx context.Context, actor, issueID, attachmentID string) (AttachmentContent, error)
}
