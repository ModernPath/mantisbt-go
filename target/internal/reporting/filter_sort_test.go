package reporting

import (
	"errors"
	"slices"
	"testing"
)

// SR-128-0 / SR-129-0: captured temporary and working sort direction vectors.
func TestCompatibilitySortVectors(t *testing.T) {
	config := filterFixtureConfig()
	lastUpdated := SortTerm{Column: "last_updated"}
	idAscending := SortTerm{Column: "id", Ascending: true}
	idDescending := SortTerm{Column: "id"}
	statusAscending := SortTerm{Column: "status", Ascending: true}
	statusDescending := SortTerm{Column: "status"}
	lastUpdatedAscending := SortTerm{Column: "last_updated", Ascending: true}

	for _, test := range []struct {
		name   string
		search bool
		fields map[string][]string
		want   []SortTerm
	}{
		{"temporary discards unpaired sort", true, map[string][]string{"sort": {"status,id"}, "dir": {"ASC"}}, []SortTerm{statusAscending}},
		{"temporary blank direction is one default direction", true, map[string][]string{"sort": {"status,id"}}, []SortTerm{statusDescending}},
		{"temporary direction alone falls back", true, map[string][]string{"dir": {"ASC"}}, []SortTerm{lastUpdated}},
		{"temporary first duplicate wins", true, map[string][]string{"sort": {"status,status,id"}, "dir": {"DESC,ASC,ASC"}}, []SortTerm{statusDescending, idAscending}},
		{"temporary skips unsupported column in place", true, map[string][]string{"sort": {"selection,id"}, "dir": {"DESC,ASC"}}, []SortTerm{idAscending}},
		{"temporary unsupported column falls back", true, map[string][]string{"sort": {"selection"}, "dir": {"ASC"}}, []SortTerm{lastUpdated}},
		{"temporary ascending is exact", true, map[string][]string{"sort": {"id"}, "dir": {"asc"}}, []SortTerm{idDescending}},
		{"working defaults unmatched direction", false, map[string][]string{"sort": {"status,id"}, "dir": {"ASC"}}, []SortTerm{statusAscending, idDescending}},
		{"working vectors retain independent directions", false, map[string][]string{"sort[]": {"status,id", "last_updated"}, "dir[]": {"ASC", "ASC"}}, []SortTerm{statusAscending, idDescending, lastUpdatedAscending}},
		{"working indexed omission preserves later directions", false, map[string][]string{"sort[0]": {"status,id"}, "sort[1]": {"last_updated"}, "dir[1]": {"ASC"}}, []SortTerm{statusDescending, idDescending, lastUpdatedAscending}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := config.Overlay(config.Defaults(test.search), test.fields, test.search)
			if err != nil || !slices.Equal(got.Sort, test.want) {
				t.Fatalf("sort = %#v, %v; want %#v", got.Sort, err, test.want)
			}
		})
	}
}

// SR-129-0: working updates prepend only when no explicit sort replaces the order.
func TestCompatibilityWorkingSortPrepend(t *testing.T) {
	config := filterFixtureConfig()
	base := config.Defaults(false)
	base.Sort = []SortTerm{{Column: "id"}}
	for _, test := range []struct {
		name   string
		fields map[string][]string
		want   []SortTerm
	}{
		{"add status", map[string][]string{"sort_add": {"status"}, "dir_add": {"ASC"}}, []SortTerm{{Column: "status", Ascending: true}, {Column: "id"}}},
		{"replace the old duplicate", map[string][]string{"sort_add": {"id"}, "dir_add": {"ASC"}}, []SortTerm{{Column: "id", Ascending: true}}},
		{"explicit replacement wins", map[string][]string{"sort": {"id"}, "dir": {"ASC"}, "sort_add": {"status"}, "dir_add": {"ASC"}}, []SortTerm{{Column: "id", Ascending: true}}},
		{"direction alone keeps order", map[string][]string{"dir": {"ASC"}}, base.Sort},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := config.Overlay(base, test.fields, false)
			if err != nil || !slices.Equal(got.Sort, test.want) {
				t.Fatalf("sort = %#v, %v; want %#v", got.Sort, err, test.want)
			}
		})
	}
}

func TestCompatibilityRejectsMalformedSortFields(t *testing.T) {
	config := filterFixtureConfig()
	for _, test := range []struct {
		name   string
		search bool
		fields map[string][]string
	}{
		{"temporary indexed form", true, map[string][]string{"sort[0]": {"id"}}},
		{"working mixed forms", false, map[string][]string{"sort[]": {"id"}, "sort[0]": {"status"}}},
		{"working repeated index", false, map[string][]string{"sort[0]": {"id", "status"}}},
		{"working sparse sort", false, map[string][]string{"sort[1]": {"id"}}},
		{"working malformed direction", false, map[string][]string{"sort[0]": {"id"}, "dir[0]": {"%zz"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := config.Overlay(config.Defaults(test.search), test.fields, test.search)
			if !errors.Is(err, ErrInvalidFilter) {
				t.Fatalf("overlay returned %v; want invalid filter", err)
			}
		})
	}
}
