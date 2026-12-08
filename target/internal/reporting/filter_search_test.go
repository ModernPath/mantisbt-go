package reporting

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// SR-128-0: decode known values only, preserve literal text, and fail closed
// before any results query sees malformed or repeated selectors.
func TestOrdinaryFilter(t *testing.T) {
	t.Run("known selectors", func(t *testing.T) {
		fields := map[string][]string{
			"q": {"%E2%80%83m%C3%BCnchen+%25_%E2%80%83"}, "status": {"in-progress"}, "ignored": {"%z"},
		}
		filter, err := ParseOrdinaryFilter(fields)
		if err != nil || filter != (OrdinaryFilter{Status: "in-progress", Query: "münchen %_"}) {
			t.Fatalf("normalized ordinary filter = %#v, %v", filter, err)
		}
	})
	t.Run("absent or blank", func(t *testing.T) {
		filter, err := ParseOrdinaryFilter(map[string][]string{"q": {"%09%E2%80%83"}, "status": {""}})
		if err != nil || filter != (OrdinaryFilter{}) {
			t.Fatalf("blank ordinary filter = %#v, %v", filter, err)
		}
	})
	for name, fields := range map[string]map[string][]string{
		"unknown status":  {"status": {"NEW"}},
		"repeated status": {"status": {"new", "new"}},
		"repeated text":   {"q": {"", ""}},
		"malformed":       {"q": {"%xx"}},
		"invalid UTF-8":   {"q": {"%ff"}},
		"null byte":       {"q": {"%00"}},
		"before trim":     {"q": {strings.Repeat("+", 129)}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseOrdinaryFilter(fields); !errors.Is(err, ErrInvalidFilter) {
				t.Fatalf("error = %v, want invalid issue filter", err)
			}
		})
	}
}

// SR-128-0: PHP-compatible token boundaries, duplicate polarity, and
// decimal/exponent alias coercion are separate from ordinary literal search.
func TestLegacySearchTerms(t *testing.T) {
	got := LegacySearchTerms(`Quartz -"the workspace" 'public note' 7.901e3 702.9 2147483648 -Quartz UTF space`)
	want := []SearchTerm{
		{Text: "Quartz", Negate: true},
		{Text: "the workspace", Negate: true},
		{Text: "public note"},
		{Text: "7.901e3", Numeric: true, Alias: 7901},
		{Text: "702.9", Numeric: true, Alias: 702},
		{Text: "2147483648"},
		{Text: "UTF space"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy terms = %#v, want %#v", got, want)
	}
}
