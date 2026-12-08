package operations

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// AttachmentRequestLimit is the fixed body limit of one attachment upload request.
const AttachmentRequestLimit int64 = 64 << 20

// DefaultAttachmentFileBytes is the per-file limit of a project without an upload policy.
const DefaultAttachmentFileBytes int64 = 5 << 20

// AttachmentPolicyReader reads the attachment configuration in the caller's
// read-only transaction. Issues provides it; until it is wired the checks
// report the attachment store as not available.
type AttachmentPolicyReader interface {
	ReadAttachmentPolicies(context.Context, pgx.Tx) (AttachmentPolicies, error)
}

// AttachmentPolicies is the attachment configuration of every project.
type AttachmentPolicies struct {
	StorageMethod string
	Projects      []AttachmentProject
}

// AttachmentProject is one project and its upload policy; a nil Policy means
// the project has none and uses the defaults.
type AttachmentProject struct {
	Name   string
	Policy *AttachmentUploadPolicy
}

// AttachmentUploadPolicy is the part of a project's upload policy the checks read.
type AttachmentUploadPolicy struct {
	Enabled      bool
	MaxFileBytes int64
}
