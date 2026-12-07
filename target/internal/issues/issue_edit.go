package issues

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalidIssueEdit        = errors.New("invalid issue edit")
	ErrIssueEditForbidden      = errors.New("issue edit forbidden")
	ErrIssueEditStale          = errors.New("stale issue edit")
	ErrIssueHandlerUnavailable = errors.New("issue handler unavailable")
)

// IssueEditDraft distinguishes omitted fields from empty values. An empty Assignee clears it.
type IssueEditDraft struct {
	IssueID                                           string
	Revision                                          int64
	Summary, Description, Steps, Additional, Assignee *string
	Priority                                          *int
}

func (d IssueEditDraft) HasFields() bool {
	return d.Summary != nil || d.Description != nil || d.Steps != nil || d.Additional != nil || d.Priority != nil
}

func (d IssueEditDraft) Validate() error {
	if !ValidID(d.IssueID) || d.Revision < 1 || (!d.HasFields() && d.Assignee == nil) {
		return ErrInvalidIssueEdit
	}
	if d.Summary != nil && (strings.TrimSpace(*d.Summary) == "" || len(*d.Summary) > 1024) {
		return ErrInvalidIssueEdit
	}
	for _, value := range []*string{d.Summary, d.Description, d.Steps, d.Additional} {
		if value != nil && (len(*value) > 16384 || !utf8.ValidString(*value) || strings.ContainsRune(*value, 0)) {
			return ErrInvalidIssueEdit
		}
	}
	if d.Assignee != nil && (len(*d.Assignee) > 255 || !utf8.ValidString(*d.Assignee) ||
		strings.TrimSpace(*d.Assignee) != *d.Assignee || strings.ContainsRune(*d.Assignee, 0)) {
		return ErrInvalidIssueEdit
	}
	return nil
}

type IssueEditResult struct {
	ProjectID string
	Revision  int64
}

type IssueEditor interface {
	EditIssue(context.Context, string, IssueEditDraft) (IssueEditResult, error)
}

// IssueEditControls is a workspace-only projection derived from the authorized issue snapshot.
type IssueEditControls struct {
	Revision               int64
	Priority               int
	Assignee, AssigneeName string
	CanEdit, CanAssign     bool
	Candidates             []IssueHandler
	NextCandidate          string
}

type IssueHandler struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type IssueHandlerPage struct {
	Candidates []IssueHandler `json:"candidates"`
	Next       string         `json:"next,omitempty"`
}
