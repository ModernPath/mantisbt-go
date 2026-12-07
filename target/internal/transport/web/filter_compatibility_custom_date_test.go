package web

import (
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/reporting"
)

// SR-129-0: Legacy component-form dates use distinct UTC boundaries for Before
// and After (filter_api.php:2253–2324, BugFilterQuery.class.php:1516–1520).
func TestCompatibilityCustomDateComponentBoundaries(t *testing.T) {
	db := openFilterDB(t)
	midnight := time.Date(2025, time.January, 15, 0, 0, 0, 0, time.UTC).Unix()
	db.exec(t, `INSERT INTO issue_custom_filter_fields (project_id,legacy_field_id,kind,read_threshold)
		VALUES ($1,94103,'date',10)`, pilotProject)
	for _, issue := range []struct {
		id    int
		epoch int64
	}{
		{701, midnight - 1},
		{702, midnight},
		{703, midnight + 1},
		{704, midnight + 2},
		{705, midnight + 86398},
		{706, midnight + 86399},
		{707, midnight + 86400},
		{708, midnight + 86401},
		{709, 0},
	} {
		db.issue(t, issue.id, firstActor, fmt.Sprintf("Custom date boundary %d", issue.id), "", "", "", "new", "public")
		db.exec(t, `INSERT INTO issue_custom_filter_values (issue_id,legacy_field_id,epoch_date)
			VALUES ($1,94103,$2)`, workspaceFixtureID(issue.id), issue.epoch)
	}
	db.issue(t, 710, firstActor, "Custom date is unset", "", "", "", "new", "public")

	for _, test := range []struct {
		name      string
		operator  int64
		overrides url.Values
		first     int64
		last      int64
		rows      []int
	}{
		{"before_day", 4, nil, 1, midnight, []int{701}},
		{"after_day", 6, nil, midnight + 86398, 2147483647, []int{707, 708}},
		{"before_explicit_boundary", 4, url.Values{"custom_field_94103_end_timestamp": {strconv.FormatInt(midnight+1, 10)}},
			1, midnight + 1, []int{701, 702}},
		{"after_explicit_boundary", 6, url.Values{"custom_field_94103_start_timestamp": {strconv.FormatInt(midnight, 10)}},
			midnight, 2147483647, []int{704, 705, 706, 707, 708}},
		{"after_maximum_boundary", 6, url.Values{"custom_field_94103_start_timestamp": {strconv.FormatInt(math.MaxInt64, 10)}},
			math.MaxInt64, 2147483647, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			fields := url.Values{
				"custom_field_94103_control":     {strconv.FormatInt(test.operator, 10)},
				"custom_field_94103_start_year":  {"2025"},
				"custom_field_94103_start_month": {"1"},
				"custom_field_94103_start_day":   {"15"},
			}
			for name, value := range test.overrides {
				fields[name] = value
			}
			temporary := db.search(t, db.session, "Custom date", "&"+fields.Encode())
			db.results(t, temporary, db.session, test.rows...)
			location := supplementalWorkingChoice(t, db, db.scope, fields)
			if got := supplementalRows(t, db, location); !slices.Equal(got, test.rows) {
				t.Errorf("Custom Date %s rows = %v; want %v", test.name, got, test.rows)
			}
			want := reporting.CustomValue{Type: reporting.CustomDate, DateOperator: test.operator,
				FirstTimestamp: test.first, LastTimestamp: test.last}
			got := db.working(t).Custom["94103"]
			if got.Type != want.Type || got.DateOperator != want.DateOperator ||
				got.FirstTimestamp != want.FirstTimestamp || got.LastTimestamp != want.LastTimestamp {
				t.Errorf("Custom Date %s stored = %+v; want %+v", test.name, got, want)
			}
		})
	}
}
