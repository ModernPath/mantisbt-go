package issues

import (
	"errors"
	"strings"
	"testing"
)

func TestNoteDraftNormalization(t *testing.T) {
	draft := NoteDraft{IssueID: "scope", Body: " \t Café\nsecond line\r\n ", Visibility: "private", SubmissionKey: "one-retry_key"}
	got, err := draft.Normalize()
	if err != nil || got.IssueID != draft.IssueID || got.Body != "Café\nsecond line" ||
		got.Visibility != draft.Visibility || got.SubmissionKey != draft.SubmissionKey {
		t.Fatalf("normalized draft = %#v, %v", got, err)
	}
	draft.Body = " " + strings.Repeat("🗒", 65535) + " "
	if got, err := draft.Normalize(); err != nil || got.Body != strings.TrimSpace(draft.Body) {
		t.Fatalf("65535 multibyte runes were rejected: %v", err)
	}
	draft.Body = "0"
	if got, err := draft.Normalize(); err != nil || got.Body != "0" {
		t.Fatalf("nonblank 0 was rejected: %v", err)
	}
	for _, body := range []string{" \t\r\n", "\u00a0", "bad\x00body", string([]byte{0xff}), strings.Repeat("🗒", 65536)} {
		draft.Body = body
		if _, err := draft.Normalize(); !errors.Is(err, ErrInvalidNote) {
			t.Fatalf("invalid body was accepted: %v", err)
		}
	}
	draft.Body = "Valid body"
	for _, visibility := range []string{"", "Private", "private "} {
		draft.Visibility = visibility
		if _, err := draft.Normalize(); !errors.Is(err, ErrInvalidNote) {
			t.Fatalf("invalid visibility %q was accepted: %v", visibility, err)
		}
	}
	draft.Visibility = "public"
	for _, key := range []string{"", "with space", "non-ASCII-å", strings.Repeat("x", 129)} {
		draft.SubmissionKey = key
		if _, err := draft.Normalize(); !errors.Is(err, ErrInvalidNote) {
			t.Fatalf("invalid submission key was accepted: %v", err)
		}
	}
}
