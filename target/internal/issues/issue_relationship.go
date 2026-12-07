package issues

import (
	"context"
	"errors"
)

var (
	ErrInvalidRelationship   = errors.New("invalid issue relationship")
	ErrRelationshipForbidden = errors.New("issue relationship change forbidden")
	ErrRelationshipStale     = errors.New("stale issue relationship")
)

const (
	RelationshipDuplicateOf = iota
	RelationshipRelated
	RelationshipParentOf
	RelationshipChildOf
	RelationshipHasDuplicate
)

type Relationship struct {
	ID, SiblingID, SiblingSummary string
	Version                       int64
	Kind                          int
	ReadOnly                      bool
}

// ComplementRelationship presents the same stored meaning from the other endpoint.
func ComplementRelationship(kind int) int {
	switch kind {
	case RelationshipParentOf:
		return RelationshipChildOf
	case RelationshipChildOf:
		return RelationshipParentOf
	case RelationshipDuplicateOf:
		return RelationshipHasDuplicate
	case RelationshipHasDuplicate:
		return RelationshipDuplicateOf
	default:
		return kind
	}
}

type RelationshipWriter interface {
	PutIssueRelationship(ctx context.Context, actor, issueID, siblingID string, kind int) error
	ReadIssueRelationshipRemoval(ctx context.Context, actor, issueID, edgeID string) (Relationship, error)
	RemoveIssueRelationship(ctx context.Context, actor, issueID, edgeID string, version int64) error
}
