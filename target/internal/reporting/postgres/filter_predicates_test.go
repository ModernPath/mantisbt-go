package postgres

import (
	"math"
	"slices"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/reporting"
)

func TestCustomDateAfterMaximumTimestamp(t *testing.T) {
	value := reporting.CustomValue{Type: reporting.CustomDate, DateOperator: 6, FirstTimestamp: math.MaxInt64}
	predicate := &compatibilityPredicate{}
	if got := predicate.custom("21", value); got != "FALSE" || len(predicate.args) != 0 {
		t.Fatalf("After the maximum timestamp must match nothing, got %q with arguments %v", got, predicate.args)
	}

	value.FirstTimestamp--
	predicate = &compatibilityPredicate{}
	got := predicate.custom("21", value)
	if !strings.Contains(got, "cf.epoch_date>") || !slices.Contains(predicate.args, any(int64(math.MaxInt64))) {
		t.Fatalf("After must preserve its strict comparison and one-second adjustment, got %q with arguments %v", got, predicate.args)
	}
}
