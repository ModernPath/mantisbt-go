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
	ErrNoteForbidden = errors.New("note write forbidden")
	ErrNoteReadOnly  = errors.New("issue is read-only")
	ErrNoteConflict  = errors.New("note submission key already used")
	ErrNoteStale     = errors.New("note version no longer current")
)

var noteSubmissionKey = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

type NoteDraft struct {
	IssueID       string
	Body          string
	Visibility    string
	SubmissionKey string
	Attachments   ParentAttachmentBatch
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
	CanEdit                      bool `json:"-"`
	CanChangeVisibility          bool `json:"-"`
	CanDelete                    bool `json:"-"`
}

type NoteEditState struct {
	ProjectID, Body string
	Version         int64
}

type NoteEditDraft struct {
	IssueID, NoteID, Body string
	Version               int64
}

type NoteEditor interface {
	ReadNoteEdit(ctx context.Context, actor, issueID, noteID string) (NoteEditState, error)
	EditNote(ctx context.Context, actor string, draft NoteEditDraft) (NoteEditState, error)
}

// Epic 945 S1: validate the bounded plain text and require explicit visibility.
func (draft NoteDraft) Normalize() (NoteDraft, error) {
	body, valid := normalizedNoteBody(draft.Body)
	if !valid ||
		(draft.Visibility != "public" && draft.Visibility != "private") || !noteSubmissionKey.MatchString(draft.SubmissionKey) {
		return NoteDraft{}, ErrInvalidNote
	}
	draft.Body = body
	return draft, nil
}

func (draft NoteEditDraft) Normalize() (NoteEditDraft, error) {
	body, valid := normalizedNoteBody(draft.Body)
	if !valid || draft.Version < 1 {
		return NoteEditDraft{}, ErrInvalidNote
	}
	draft.Body = body
	return draft, nil
}

func normalizedNoteBody(body string) (string, bool) {
	if !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
		return "", false
	}
	body = strings.TrimSpace(body)
	return body, body != "" && utf8.RuneCountInString(body) <= 65535
}
