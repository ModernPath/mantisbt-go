package issues

import (
	"errors"
	"testing"
)

func TestRelationshipPairIsStableFromEitherEndpoint(t *testing.T) {
	for _, tc := range []struct{ kind, reverse RelationshipKind }{
		{RelationshipDuplicateOf, RelationshipHasDuplicate},
		{RelationshipRelated, RelationshipRelated},
		{RelationshipParentOf, RelationshipChildOf},
		{RelationshipChildOf, RelationshipParentOf},
		{RelationshipHasDuplicate, RelationshipDuplicateOf},
	} {
		forward, err := NewRelationshipPair("a", "b", tc.kind)
		if err != nil {
			t.Fatal(err)
		}
		reverse, err := NewRelationshipPair("b", "a", tc.reverse)
		if err != nil || reverse != forward {
			t.Fatalf("kind %d: forward %+v, reverse %+v, error %v", tc.kind, forward, reverse, err)
		}
		if forward.Kind != tc.kind {
			t.Fatalf("lower endpoint kind = %d, want %d", forward.Kind, tc.kind)
		}
		if opposite, ok := forward.KindAt("b"); !ok || opposite != tc.reverse {
			t.Fatalf("reverse kind = %d, present = %t, want %d", opposite, ok, tc.reverse)
		}
		if _, ok := forward.KindAt("other"); ok {
			t.Fatal("foreign issue received a relationship kind")
		}
	}
}

func TestRelationshipPairRejectsInvalidEndpointsAndType(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		kind     RelationshipKind
	}{
		{"a", "a", RelationshipRelated}, {"a", "", RelationshipRelated},
		{"", "b", RelationshipRelated}, {"a", "b", -1}, {"a", "b", 5},
	} {
		if _, err := NewRelationshipPair(tc.from, tc.to, tc.kind); !errors.Is(err, ErrInvalidRelationship) {
			t.Fatalf("draft %+v: error %v", tc, err)
		}
	}
}
