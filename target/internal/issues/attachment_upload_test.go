package issues

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"strings"
	"testing"
)

func TestAttachmentUploadWholeBatchValidation(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	policy := AttachmentUploadPolicy{MaxBytes: int64(encoded.Len()), MaxFiles: 2}
	draft := AttachmentUploadDraft{SubmissionKey: "fixture-one", Files: []AttachmentUploadFile{
		{Name: "test.txt", Content: []byte("exact UTF-8 café\r\n")}, {Name: "graphic.PNG", Content: encoded.Bytes()},
	}}
	media, err := draft.Validate(policy)
	if err != nil || len(media) != 2 || media[0] != "text/plain" || media[1] != "image/png" {
		t.Fatalf("valid batch = %v, %v", media, err)
	}
	for _, c := range []struct {
		file AttachmentUploadFile
		err  error
	}{
		{AttachmentUploadFile{Name: "../text.txt", Content: []byte("valid")}, ErrInvalidAttachmentUpload},
		{AttachmentUploadFile{Name: "drive:text.txt", Content: []byte("valid")}, ErrInvalidAttachmentUpload},
		{AttachmentUploadFile{Name: "bad\nname.txt", Content: []byte("valid")}, ErrInvalidAttachmentUpload},
		{AttachmentUploadFile{Name: strings.Repeat("é", 247) + ".txt", Content: []byte("valid")}, ErrInvalidAttachmentUpload},
		{AttachmentUploadFile{Name: "empty.txt"}, ErrInvalidAttachmentUpload},
		{AttachmentUploadFile{Name: "wrong.txt", Content: []byte{'a', 0}}, ErrInvalidAttachmentUpload},
		{AttachmentUploadFile{Name: "wrong.txt", Content: []byte{0xff}}, ErrInvalidAttachmentUpload},
		{AttachmentUploadFile{Name: "wrong.png", Content: []byte("valid text")}, ErrInvalidAttachmentUpload},
		{AttachmentUploadFile{Name: "wrong.png", Content: encoded.Bytes()[:encoded.Len()-1]}, ErrInvalidAttachmentUpload},
		{AttachmentUploadFile{Name: "unknown.html", Content: []byte("valid text")}, ErrInvalidAttachmentUpload},
		{AttachmentUploadFile{Name: "large.txt", Content: bytes.Repeat([]byte("x"), encoded.Len()+1)}, ErrAttachmentUploadTooLarge},
	} {
		batch := draft
		batch.Files = []AttachmentUploadFile{draft.Files[0], c.file}
		if result, err := batch.Validate(policy); !errors.Is(err, c.err) || result != nil {
			t.Fatalf("invalid file %q accepted: %v, %v", c.file.Name, result, err)
		}
	}
	draft.Files = append(draft.Files, draft.Files[0])
	if _, err := draft.Validate(policy); !errors.Is(err, ErrAttachmentUploadTooLarge) {
		t.Fatalf("oversized batch accepted: %v", err)
	}
}
