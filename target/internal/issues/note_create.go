package issues

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalidNote   = errors.New("invalid note")
	ErrNoteForbidden = errors.New("note creation forbidden")
	ErrNoteReadOnly  = fmt.Errorf("%w: issue is read-only", ErrNoteForbidden)
	ErrNoteConflict  = errors.New("note submission key already used")
)

var noteSubmissionKey = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

type NoteDraft struct {
	IssueID       string
	Body          string
	Visibility    string
	SubmissionKey string
}

type NoteCreation struct {
	ID        string
	ProjectID string
	Replayed  bool
}

// Normalize validates the bounded text-only note payload and removes surrounding space.
func (draft NoteDraft) Normalize() (NoteDraft, error) {
	body, err := normalizeNoteBody(draft.Body)
	if err != nil || !validNoteVisibility(draft.Visibility) || !noteSubmissionKey.MatchString(draft.SubmissionKey) {
		return NoteDraft{}, ErrInvalidNote
	}
	draft.Body = body
	return draft, nil
}

func normalizeNoteBody(body string) (string, error) {
	if !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
		return "", ErrInvalidNote
	}
	body = strings.TrimSpace(body)
	if body == "" || utf8.RuneCountInString(body) > 65535 {
		return "", ErrInvalidNote
	}
	return body, nil
}
