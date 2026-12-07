package issues

import (
	"errors"
	"reflect"
	"testing"

	"mantisbtmodern.local/pilot/internal/projects"
)

const (
	originalCategory = "12345678-0000-4000-8000-000000000001"
	matchingCategory = "12345678-0000-4000-8000-000000000002"
	defaultCategory  = "12345678-0000-4000-8000-000000000003"
)

func TestIssueMovePlansVerifiedDestination(t *testing.T) {
	text := "existing value"
	date := int64(1770000000)
	current := IssueMoveState{
		CategoryID: originalCategory, Status: projects.IssueStatus{Key: "feedback", Code: 20},
		Resolution: projects.IssueResolution{Key: "reopened", Code: 30},
		Versions:   IssueMoveVersions{Version: "1.0", FixedIn: "1.1"},
		Fields: []IssueMoveField{{ID: 1, Text: &text}, {ID: 2, Choices: []string{"on-site"}},
			{ID: 3, Date: &date}, {ID: 4}},
	}
	destination := IssueMoveDestination{
		Category: IssueMoveCategory{SourceEligibility: IssueMoveCategoryRetain},
		Workflow: projects.DefaultIssueWritePolicy(),
		Versions: &IssueMoveVersions{Version: "2.0", FixedIn: "2.1"}, FieldsVerified: true,
		Fields: []IssueMoveFieldMapping{
			{SourceID: 2, Destination: IssueMoveField{ID: 12, Choices: []string{"office"}}},
			{SourceID: 1, Destination: IssueMoveField{ID: 11, Text: &text}},
			{SourceID: 3, Destination: IssueMoveField{ID: 13, Date: &date}},
		},
	}
	got, err := PlanIssueMove(current, destination)
	if err != nil {
		t.Fatal(err)
	}
	want := IssueMoveState{
		CategoryID: originalCategory, Status: current.Status, Resolution: current.Resolution,
		Versions: *destination.Versions, Fields: []IssueMoveField{
			{ID: 11, Text: &text}, {ID: 12, Choices: []string{"office"}}, {ID: 13, Date: &date},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("move plan = %#v, want %#v", got, want)
	}
}

func TestIssueMoveCategoryRefusesUnverifiedFallbackAndAmbiguity(t *testing.T) {
	current := IssueMoveState{CategoryID: originalCategory, Status: projects.IssueStatus{Key: "new", Code: 10},
		Resolution: projects.IssueResolution{Key: "open", Code: 10}}
	for _, tc := range []struct {
		name     string
		category IssueMoveCategory
		fieldsOK bool
		want     string
	}{
		{"single same-name before default", IssueMoveCategory{IssueMoveCategoryIneligible, []string{matchingCategory}, defaultCategory}, true, matchingCategory},
		{"verified configured default", IssueMoveCategory{IssueMoveCategoryIneligible, nil, defaultCategory}, true, defaultCategory},
		{"unknown must not use a default", IssueMoveCategory{IssueMoveCategoryUnverified, nil, defaultCategory}, true, ""},
		{"ambiguous must not use a default", IssueMoveCategory{IssueMoveCategoryIneligible, []string{matchingCategory, originalCategory}, defaultCategory}, true, ""},
		{"missing destination category", IssueMoveCategory{SourceEligibility: IssueMoveCategoryIneligible}, true, ""},
		{"ineligible source cannot serve as the default", IssueMoveCategory{IssueMoveCategoryIneligible, nil, originalCategory}, true, ""},
		{"unknown field policy despite no populated value", IssueMoveCategory{SourceEligibility: IssueMoveCategoryRetain}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PlanIssueMove(current, IssueMoveDestination{Category: tc.category, Workflow: projects.DefaultIssueWritePolicy(), FieldsVerified: tc.fieldsOK})
			if tc.want == "" {
				if !errors.Is(err, ErrIssueMoveMapping) || !reflect.DeepEqual(got, IssueMoveState{}) {
					t.Fatalf("move = %#v, %v, want mapping refusal", got, err)
				}
			} else if err != nil || got.CategoryID != tc.want {
				t.Fatalf("move category = %q, %v, want %q", got.CategoryID, err, tc.want)
			}
		})
	}
}

func TestIssueMoveRefusesUnmappedPopulatedValues(t *testing.T) {
	text := "existing"
	changed := "different"
	current := IssueMoveState{CategoryID: originalCategory,
		Status: projects.IssueStatus{Key: "new", Code: 10}, Resolution: projects.IssueResolution{Key: "open", Code: 10},
		Versions: IssueMoveVersions{Target: "next"}, Fields: []IssueMoveField{{ID: 1, Text: &text}, {ID: 2, Choices: []string{"a", "b"}}}}
	validDestination := func() IssueMoveDestination {
		return IssueMoveDestination{Category: IssueMoveCategory{SourceEligibility: IssueMoveCategoryRetain},
			Workflow: projects.DefaultIssueWritePolicy(), Versions: &IssueMoveVersions{Target: "future"}, FieldsVerified: true,
			Fields: []IssueMoveFieldMapping{{SourceID: 1, Destination: IssueMoveField{ID: 11, Text: &text}},
				{SourceID: 2, Destination: IssueMoveField{ID: 12, Choices: []string{"a", "b"}}}}}
	}
	for _, tc := range []struct {
		name  string
		alter func(*IssueMoveState, *IssueMoveDestination)
	}{
		{"workflow identities disagree", func(current *IssueMoveState, _ *IssueMoveDestination) { current.Status.Key = "closed" }},
		{"resolution identities disagree", func(current *IssueMoveState, _ *IssueMoveDestination) { current.Resolution.Key = "fixed" }},
		{"unmapped version", func(_ *IssueMoveState, d *IssueMoveDestination) { d.Versions = nil }},
		{"dropped version", func(_ *IssueMoveState, d *IssueMoveDestination) { d.Versions.Target = "" }},
		{"unmapped field", func(_ *IssueMoveState, d *IssueMoveDestination) { d.Fields = d.Fields[:1] }},
		{"ambiguous field", func(_ *IssueMoveState, d *IssueMoveDestination) { d.Fields = append(d.Fields, d.Fields[0]) }},
		{"colliding destination field", func(_ *IssueMoveState, d *IssueMoveDestination) { d.Fields[1].Destination.ID = 11 }},
		{"changed text", func(_ *IssueMoveState, d *IssueMoveDestination) { d.Fields[0].Destination.Text = &changed }},
		{"dropped choice", func(_ *IssueMoveState, d *IssueMoveDestination) { d.Fields[1].Destination.Choices = []string{"a"} }},
		{"repeated choice is not a full mapping", func(_ *IssueMoveState, d *IssueMoveDestination) { d.Fields[1].Destination.Choices = []string{"a", "a"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, destination := current, validDestination()
			tc.alter(&state, &destination)
			if got, err := PlanIssueMove(state, destination); !errors.Is(err, ErrIssueMoveMapping) || !reflect.DeepEqual(got, IssueMoveState{}) {
				t.Fatalf("move = %#v, %v, want mapping refusal", got, err)
			}
		})
	}
}
