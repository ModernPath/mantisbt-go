package issues

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	ErrAttachmentUploadForbidden = errors.New("attachment upload forbidden")
	ErrAttachmentUploadConflict  = errors.New("attachment submission conflict")
	ErrAttachmentUploadTooLarge  = errors.New("attachment upload too large")
	ErrInvalidAttachmentUpload   = errors.New("invalid attachment upload")
)

const (
	AttachmentUploadScalarBytes = 3 * 1024
	AttachmentUploadPartBytes   = 8 * 1024
	attachmentUploadMaxBody     = 64 * 1024 * 1024
)

type AttachmentUploadLimits struct {
	FileBytes int64 `json:"file_bytes"`
	Files     int   `json:"files"`
	BodyBytes int64 `json:"body_bytes"`
}

// NewAttachmentUploadLimits reserves a bounded request budget for three scalar parts and MIME framing.
func NewAttachmentUploadLimits(fileBytes int64, files int) (AttachmentUploadLimits, error) {
	if fileBytes < 1 || fileBytes > attachmentUploadMaxBody || files < 1 || files > attachmentUploadMaxBody/AttachmentUploadPartBytes {
		return AttachmentUploadLimits{}, errors.New("invalid attachment upload limits")
	}
	framing := int64(files+5)*AttachmentUploadPartBytes + AttachmentUploadScalarBytes
	if framedBytes := attachmentUploadMaxBody - framing; framedBytes < 1 || fileBytes > framedBytes/int64(files) {
		return AttachmentUploadLimits{}, errors.New("attachment limits exceed the transport capacity")
	}
	return AttachmentUploadLimits{FileBytes: fileBytes, Files: files, BodyBytes: int64(files)*fileBytes + framing}, nil
}

type AttachmentUploadPolicy struct {
	Limits     AttachmentUploadLimits
	Allow      []string
	Deny       []string
	MediaTypes map[string]string
}

func (policy AttachmentUploadPolicy) Validate() error {
	validExtension := func(ext string) bool {
		return ext != "" && strings.IndexFunc(ext, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("_+-", r))
		}) == -1
	}
	for _, extensions := range [][]string{policy.Allow, policy.Deny} {
		for _, ext := range extensions {
			if !validExtension(ext) {
				return errors.New("invalid attachment extension policy")
			}
		}
	}
	for ext, configured := range policy.MediaTypes {
		mediaType, _, err := mime.ParseMediaType(configured)
		if !validExtension(ext) || err != nil || mediaType != configured || !strings.Contains(mediaType, "/") || strings.Contains(mediaType, "*") {
			return errors.New("invalid attachment media policy")
		}
	}
	return nil
}

type IncomingAttachment struct {
	Filename string
	Bytes    []byte
}

type AttachmentUploadDraft struct {
	IssueID       string
	NoteID        string
	SubmissionKey string
	EnvelopeBytes int64
	Files         []IncomingAttachment
}

type AttachmentReceipt struct {
	ID        string `json:"id"`
	Filename  string `json:"filename"`
	MediaType string `json:"media_type"`
	ByteCount int    `json:"byte_count"`
}

type AttachmentUploadResult struct {
	Files []AttachmentReceipt `json:"files"`
}

type AttachmentUploader interface {
	AttachmentUploadLimits(ctx context.Context, actor, issueID, noteID string) (AttachmentUploadLimits, error)
	UploadAttachments(ctx context.Context, actor string, draft AttachmentUploadDraft) (AttachmentUploadResult, error)
}

// Process checks the full ordered batch and fingerprints its immutable validated contents.
func (policy AttachmentUploadPolicy) Process(draft AttachmentUploadDraft) ([]AttachmentContent, [32]byte, error) {
	if err := policy.Validate(); err != nil {
		return nil, [32]byte{}, err
	}
	if len(draft.Files) > policy.Limits.Files || draft.EnvelopeBytes > policy.Limits.BodyBytes {
		return nil, [32]byte{}, ErrAttachmentUploadTooLarge
	}
	if len(draft.Files) == 0 || !validAttachmentSubmissionKey(draft.SubmissionKey) || draft.EnvelopeBytes < 0 {
		return nil, [32]byte{}, ErrInvalidAttachmentUpload
	}
	type fingerprintEntry struct {
		Name, Media string
		Digest      [32]byte
	}
	files := make([]AttachmentContent, 0, len(draft.Files))
	fingerprints := make([]fingerprintEntry, 0, len(draft.Files))
	seen := make(map[string]bool, len(draft.Files))
	for _, incoming := range draft.Files {
		if int64(len(incoming.Bytes)) > policy.Limits.FileBytes {
			return nil, [32]byte{}, ErrAttachmentUploadTooLarge
		}
		name := incoming.Filename
		folded := strings.ToLower(name)
		if !validAttachmentUploadFilename(name) || seen[folded] {
			return nil, [32]byte{}, ErrInvalidAttachmentUpload
		}
		seen[folded] = true
		ext := strings.TrimPrefix(path.Ext(folded), ".")
		mediaType, _, err := mime.ParseMediaType(http.DetectContentType(incoming.Bytes))
		if err != nil {
			return nil, [32]byte{}, err
		}
		if includesExtension(policy.Deny, ext) || (len(policy.Allow) > 0 && !includesExtension(policy.Allow, ext)) ||
			(policy.MediaTypes[ext] != "" && mediaType != policy.MediaTypes[ext]) {
			return nil, [32]byte{}, ErrInvalidAttachmentUpload
		}
		files = append(files, AttachmentContent{Filename: name, MediaType: mediaType, Bytes: incoming.Bytes})
		fingerprints = append(fingerprints, fingerprintEntry{Name: name, Media: mediaType, Digest: sha256.Sum256(incoming.Bytes)})
	}
	serialized, err := json.Marshal(fingerprints)
	if err != nil {
		return nil, [32]byte{}, err
	}
	return files, sha256.Sum256(append([]byte("workspace.attachment-upload.v1\x00"), serialized...)), nil
}

func includesExtension(extensions []string, ext string) bool {
	for _, entry := range extensions {
		if entry == ext {
			return true
		}
	}
	return false
}

func validAttachmentSubmissionKey(value string) bool {
	return len(value) > 0 && len(value) <= 128 && strings.IndexFunc(value, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) == -1
}

func validAttachmentUploadFilename(name string) bool {
	if !utf8.ValidString(name) || len(name) > 1024 || utf8.RuneCountInString(name) > 250 || strings.TrimSpace(name) != name ||
		strings.HasSuffix(name, ".") || strings.ContainsAny(name, "/\\:") || strings.ContainsAny(name, "<>\"|?*") ||
		strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return false
	}
	stem := strings.TrimSuffix(name, path.Ext(name))
	return strings.Trim(stem, ". \t") != ""
}
