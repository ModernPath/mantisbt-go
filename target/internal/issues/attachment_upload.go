package issues

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	ErrInvalidAttachmentUpload   = errors.New("invalid attachment upload")
	ErrAttachmentUploadTooLarge  = errors.New("attachment upload exceeds project limits")
	ErrAttachmentUploadConflict  = errors.New("attachment upload key already used")
	ErrAttachmentUploadForbidden = errors.New("attachment upload forbidden")
	ErrAttachmentUploadReadOnly  = fmt.Errorf("%w: issue is read-only", ErrAttachmentUploadForbidden)
)

// A small pixel budget limits the work before any PNG is accepted by the fixture.
const uploadPNGMaxPixels = 4 * 1024 * 1024

type AttachmentUploadPolicy struct {
	IssueID   string
	ProjectID string
	NoteID    string
	MaxBytes  int64
	MaxFiles  int
	ReadOnly  bool
}

type AttachmentUploadFile struct {
	Name    string
	Content []byte
}

type AttachmentUploadDraft struct {
	IssueID       string
	NoteID        string
	SubmissionKey string
	Files         []AttachmentUploadFile
}

type AttachmentUploadResult struct {
	ProjectID     string
	AttachmentIDs []string
	Replayed      bool
}

// Validate checks the entire batch and returns media types determined from the accepted files.
func (draft AttachmentUploadDraft) Validate(policy AttachmentUploadPolicy) ([]string, error) {
	if len(draft.Files) == 0 || !noteSubmissionKey.MatchString(draft.SubmissionKey) {
		return nil, ErrInvalidAttachmentUpload
	}
	if len(draft.Files) > policy.MaxFiles {
		return nil, ErrAttachmentUploadTooLarge
	}
	media := make([]string, 0, len(draft.Files))
	for _, file := range draft.Files {
		if int64(len(file.Content)) > policy.MaxBytes {
			return nil, ErrAttachmentUploadTooLarge
		}
		fileType, err := validateUploadFile(file)
		if err != nil {
			return nil, err
		}
		media = append(media, fileType)
	}
	return media, nil
}

func validateUploadFile(file AttachmentUploadFile) (string, error) {
	name := file.Name
	if len(file.Content) == 0 || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 250 ||
		strings.ContainsAny(name, `/\:`) || strings.ContainsFunc(name, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) {
		return "", ErrInvalidAttachmentUpload
	}
	extension := path.Ext(name)
	if strings.TrimSpace(strings.TrimSuffix(name, extension)) == "" {
		return "", ErrInvalidAttachmentUpload
	}
	switch strings.ToLower(extension) {
	case ".txt":
		if utf8.Valid(file.Content) && !bytes.ContainsRune(file.Content, 0) {
			return "text/plain", nil
		}
	case ".png":
		if validUploadPNG(file.Content) {
			return "image/png", nil
		}
	}
	return "", ErrInvalidAttachmentUpload
}

func validUploadPNG(data []byte) bool {
	reader := bytes.NewReader(data)
	cfg, err := png.DecodeConfig(reader)
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > uploadPNGMaxPixels/cfg.Height {
		return false
	}
	reader.Reset(data)
	_, err = png.Decode(reader)
	return err == nil && reader.Len() == 0
}
