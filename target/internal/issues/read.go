package issues

import (
	"context"
	"errors"
	"time"
)

var (
	ErrIssueUnavailable = errors.New("issue unavailable")
	ErrIssueProjection  = errors.New("required issue projection missing")
)

type ReadMode uint8

const (
	ReadDetail ReadMode = iota
	ReadList
)

type IssueProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type HistoryEvent struct {
	Type       string     `json:"type"`
	Actor      string     `json:"actor"`
	NoteID     string     `json:"-"`
	OccurredAt *time.Time `json:"occurred_at,omitempty"`
}

type AttachmentSummary struct {
	ID        string `json:"id"`
	Filename  string `json:"filename"`
	MediaType string `json:"media_type"`
	ByteCount int    `json:"byte_count"`
	CanRemove bool   `json:"-"`
}

type Details struct {
	ID                     string                  `json:"id"`
	Project                IssueProject            `json:"project"`
	Category               string                  `json:"category"`
	Reporter               string                  `json:"reporter"`
	Summary                string                  `json:"summary"`
	Description            string                  `json:"description"`
	StepsToReproduce       string                  `json:"steps_to_reproduce"`
	AdditionalInformation  string                  `json:"additional_information"`
	Status                 string                  `json:"status"`
	Resolution             string                  `json:"resolution"`
	Visibility             string                  `json:"visibility"`
	Priority               int                     `json:"priority"`
	Assignee               *string                 `json:"assignee"`
	History                []HistoryEvent          `json:"history"`
	Attachments            []AttachmentSummary     `json:"attachments,omitempty"`
	Notes                  []Note                  `json:"-"`
	CanCreateNote          bool                    `json:"-"`
	CanCreatePrivateNote   bool                    `json:"-"`
	WriteRevision          int64                   `json:"-"`
	Edit                   *IssueEditControls      `json:"-"`
	Lifecycle              *IssueLifecycleControls `json:"-"`
	DuplicateRevision      int64                   `json:"-"`
	Relationships          []Relationship          `json:"-"`
	CanManageRelationships bool                    `json:"-"`
}

type ProfileReader interface {
	Username(actorID string) (string, bool)
}

type DetailStore interface {
	ReadIssue(ctx context.Context, actorID, issueID string) (Details, error)
}

type Reading struct {
	store DetailStore
}

func NewReading(store DetailStore) *Reading {
	return &Reading{store: store}
}

// GetIssue exposes the authorized durable projection to application adapters (SR-327-0).
func (r *Reading) GetIssue(ctx context.Context, actorID, issueID string) (Details, error) {
	if actorID == "" || !ValidID(issueID) {
		return Details{}, ErrIssueUnavailable
	}
	return r.store.ReadIssue(ctx, actorID, issueID)
}
