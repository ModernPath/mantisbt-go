package issues

import (
	"errors"
	"time"
)

var ErrInvalidRelationship = errors.New("invalid issue relationship")

// RelationshipKind uses the numeric types understood by the Reporting filters.
type RelationshipKind int

const (
	RelationshipDuplicateOf RelationshipKind = iota
	RelationshipRelated
	RelationshipParentOf
	RelationshipChildOf
	RelationshipHasDuplicate
)

func (kind RelationshipKind) complement() (RelationshipKind, bool) {
	switch kind {
	case RelationshipDuplicateOf:
		return RelationshipHasDuplicate, true
	case RelationshipRelated:
		return RelationshipRelated, true
	case RelationshipParentOf:
		return RelationshipChildOf, true
	case RelationshipChildOf:
		return RelationshipParentOf, true
	case RelationshipHasDuplicate:
		return RelationshipDuplicateOf, true
	default:
		return 0, false
	}
}

// RelationshipPair represents one unordered pair. Kind is relative to First.
// Callers supply the canonical issue IDs returned by the authorized issue read.
type RelationshipPair struct {
	First, Second string
	Kind          RelationshipKind
}

func NewRelationshipPair(source, target string, kind RelationshipKind) (RelationshipPair, error) {
	reverse, valid := kind.complement()
	if !valid || source == "" || target == "" || source == target {
		return RelationshipPair{}, ErrInvalidRelationship
	}
	if source > target {
		return RelationshipPair{First: target, Second: source, Kind: reverse}, nil
	}
	return RelationshipPair{First: source, Second: target, Kind: kind}, nil
}

func (pair RelationshipPair) KindAt(issueID string) (RelationshipKind, bool) {
	switch issueID {
	case pair.First:
		_, valid := pair.Kind.complement()
		return pair.Kind, valid
	case pair.Second:
		return pair.Kind.complement()
	default:
		return 0, false
	}
}

var (
	ErrRelationshipUnavailable = errors.New("issue relationship unavailable")
	ErrRelationshipForbidden   = errors.New("issue relationship forbidden")
	ErrRelationshipStale       = errors.New("issue relationship changed")
	ErrRelationshipConflict    = errors.New("issue relationship conflicts with the reviewed link")
)

type RelationshipView struct {
	ID            string
	IssueID       string
	ProjectID     string
	PeerIssueID   string
	PeerProjectID string
	PeerSummary   string
	Kind          RelationshipKind
	Version       int64
}

// RelationshipActivity is the attributed history of a relationship to a currently visible issue.
type RelationshipActivity struct {
	RelationshipID string
	PeerIssueID    string
	PeerProjectID  string
	PeerSummary    string
	Actor          string
	Action         string
	PreviousKind   *RelationshipKind
	NextKind       *RelationshipKind
	CreatedAt      time.Time
}

type RelationshipPanel struct {
	MayWrite bool
	Links    []RelationshipView
	History  []RelationshipActivity
}

type RelationshipDraft struct {
	IssueID     string
	PeerIssueID string
	Kind        RelationshipKind
}

type RelationshipRemovalDraft struct {
	IssueID        string
	RelationshipID string
	Version        int64
}
