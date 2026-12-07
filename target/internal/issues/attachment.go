package issues

import "errors"

var ErrAttachmentUnavailable = errors.New("attachment unavailable")

// AttachmentContent is the Issues-owned projection for the imported file rehearsal.
type AttachmentContent struct {
	Name      string
	MediaType string
	Bytes     []byte
}
