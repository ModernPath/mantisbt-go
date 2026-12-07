package issues

import "crypto/sha256"

const NoteFormScalarBytes = 1 << 20
const NoteFormScalarParts = 4

// ParentAttachmentBatch retains the file order and request size for a report or note receipt.
type ParentAttachmentBatch struct {
	Files         []IncomingAttachment
	EnvelopeBytes int64
}

func (batch ParentAttachmentBatch) Process(policy AttachmentUploadPolicy, key string, scalarBytes int64, scalarParts int) ([]AttachmentContent, [32]byte, error) {
	limits, err := policy.ParentFormLimits(scalarBytes, scalarParts)
	if err != nil {
		return nil, [32]byte{}, err
	}
	policy.Limits = limits
	return policy.Process(AttachmentUploadDraft{SubmissionKey: key, EnvelopeBytes: batch.EnvelopeBytes, Files: batch.Files})
}

func (policy AttachmentUploadPolicy) ParentFormLimits(scalarBytes int64, scalarParts int) (AttachmentUploadLimits, error) {
	framing := int64(policy.Limits.Files+scalarParts+2)*AttachmentUploadPartBytes + scalarBytes
	if policy.Limits.Files < 1 || framing < 0 || framing > attachmentUploadMaxBody ||
		policy.Limits.FileBytes > (attachmentUploadMaxBody-framing)/int64(policy.Limits.Files) {
		return AttachmentUploadLimits{}, ErrAttachmentUploadTooLarge
	}
	policy.Limits.BodyBytes = int64(policy.Limits.Files)*policy.Limits.FileBytes + framing
	return policy.Limits, nil
}

// ParentAttachmentFingerprint keeps the no-file receipt identity intact. Call only for a nonempty batch.
func ParentAttachmentFingerprint(parent, files [32]byte) [32]byte {
	value := append([]byte("workspace.parent-attachments.v1\x00"), parent[:]...)
	return sha256.Sum256(append(value, files[:]...))
}
