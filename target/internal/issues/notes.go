package issues

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrInvalidNote   = errors.New("invalid note")
	ErrNoteForbidden = errors.New("note creation forbidden")
	ErrNoteReadOnly  = errors.New("issue is read-only")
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
}

type NoteCreator interface {
	CreateNote(ctx context.Context, actor string, draft NoteDraft) (NoteCreation, error)
}

type Note struct {
	ID, Body, Author, Visibility string
	CreatedAt                    *time.Time
}

// Epic 945 S1: validate the bounded plain text and require explicit visibility.
func (draft NoteDraft) Normalize() (NoteDraft, error) {
	if !utf8.ValidString(draft.Body) || strings.ContainsRune(draft.Body, 0) {
		return NoteDraft{}, ErrInvalidNote
	}
	draft.Body = strings.TrimSpace(draft.Body)
	if draft.Body == "" || utf8.RuneCountInString(draft.Body) > 65535 ||
		(draft.Visibility != "public" && draft.Visibility != "private") || !noteSubmissionKey.MatchString(draft.SubmissionKey) {
		return NoteDraft{}, ErrInvalidNote
	}
	return draft, nil
}
