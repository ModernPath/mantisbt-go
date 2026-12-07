package postgres

import (
	"context"
	"errors"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

func TestRelationshipRejectsInvalidInputBeforeStorage(t *testing.T) {
	const first = "30190000-0000-4000-8000-000000000033"
	const second = "30190000-0000-4000-8000-000000000034"
	repo := &IssueReader{}
	ctx := context.Background()
	for _, draft := range []issues.RelationshipDraft{
		{IssueID: first, PeerIssueID: first, Kind: issues.RelationshipRelated},
		{IssueID: first, PeerIssueID: second, Kind: 99},
	} {
		if _, err := repo.SaveRelationship(ctx, "actor", draft); !errors.Is(err, issues.ErrInvalidRelationship) {
			t.Fatalf("draft %+v: %v", draft, err)
		}
	}
	if _, err := repo.SaveRelationship(ctx, "actor", issues.RelationshipDraft{IssueID: first, PeerIssueID: "invalid"}); !errors.Is(err, issues.ErrRelationshipUnavailable) {
		t.Fatalf("invalid scope: %v", err)
	}
	if _, err := repo.ReadRelationshipRemoval(ctx, "", first, second); !errors.Is(err, issues.ErrRelationshipUnavailable) {
		t.Fatalf("missing actor: %v", err)
	}
	if _, err := repo.RemoveRelationship(ctx, "actor", issues.RelationshipRemovalDraft{IssueID: first, RelationshipID: second}); !errors.Is(err, issues.ErrInvalidRelationship) {
		t.Fatalf("invalid version: %v", err)
	}
}

func TestReviewedDuplicateRequiresScopeAndValidation(t *testing.T) {
	const first = "30190000-0000-4000-8000-000000000033"
	const second = "30190000-0000-4000-8000-000000000034"
	repo := &IssueReader{}
	ctx := context.Background()
	if _, err := repo.LinkReviewedDuplicate(ctx, nil, "actor", first, second, nil); !errors.Is(err, issues.ErrInvalidRelationship) {
		t.Fatalf("no validator: %v", err)
	}
	if _, err := repo.LinkReviewedDuplicate(ctx, nil, "", first, second, nil); !errors.Is(err, issues.ErrRelationshipUnavailable) {
		t.Fatalf("missing actor: %v", err)
	}
}
