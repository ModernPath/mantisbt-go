package reporting

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func filterFixtureConfig() FilterConfig {
	return FilterConfig{
		PageSize: 2, HideStatus: 80, Sticky: true, Highlight: 12, DefaultView: FilterAdvanced,
		Clock: func() time.Time { return time.Date(2025, time.January, 15, 11, 0, 0, 0, time.UTC) },
		Registrations: map[string]PluginRegistration{
			"pilotfilterprobe_match_none": {
				Default:  PluginValue{Type: PluginInteger},
				Validate: func(value PluginValue) bool { return value.Integer == 0 || value.Integer == 1 },
			},
		},
		CustomFields: map[string]CustomRegistration{
			"20": {Type: CustomEnum, Options: []string{"Active", "Dormant"}},
			"21": {Type: CustomDate},
		},
	}
}

// SR-128-0 and SR-129-0: defaults, typed values, preservation and resets
// are observable separately from any resulting authorized issue set.
func TestCompatibilityOverlayAndGeneralize(t *testing.T) {
	config := filterFixtureConfig()
	working := config.Defaults(false)
	search := config.Defaults(true)
	if working.Numbers["project_id"][0] != CurrentScope || search.Numbers["project_id"][0] != AnySelector ||
		working.Numbers["hide_status"][0] != NoneSelector || search.Numbers["hide_status"][0] != 80 {
		t.Fatalf("working/search defaults = %#v / %#v", working.Numbers, search.Numbers)
	}
	with, err := config.Overlay(working, map[string][]string{
		"search": {"Quartz+-private"}, "reporter_id[]": {"7", "8"}, "status[]": {"10"},
		"category_id[]": {"SaaS%20Portal"}, "build": {"0.12"}, "relationship_type": {"2"},
		"relationship_bug": {"26"}, "custom_field_20": {"Active"}, "custom_field_21_control": {"2"},
		"custom_field_21_start_timestamp": {"1735689600"}, "custom_field_21_end_timestamp": {"1735775999"},
		"pilotfilterprobe_match_none": {"1"}, "sort": {"status,id,status"}, "dir": {"ASC,DESC,ASC"},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if with.Search != "Quartz -private" || !reflect.DeepEqual(with.Numbers["reporter_id"], []int64{7, 8}) ||
		!reflect.DeepEqual(with.Strings["category_id"], []string{"SaaS Portal"}) ||
		with.Relationship != 2 || with.RelatedIssue != 26 || with.Custom["20"].Choices[0] != "Active" ||
		with.Custom["21"].LastTimestamp != 1735775999 || with.Plugins["pilotfilterprobe_match_none"].Integer != 1 ||
		!reflect.DeepEqual(with.Sort, []SortTerm{{Column: "status", Ascending: true}, {Column: "id"}}) {
		t.Fatalf("typed filter = %#v", with)
	}
	merge, err := config.Overlay(with, map[string][]string{"status": {"50"}, "pilotfilterprobe_match_none": {"9"}}, false)
	if err != nil || merge.Search != with.Search || merge.Custom["21"].FirstTimestamp != with.Custom["21"].FirstTimestamp ||
		merge.Numbers["status"][0] != 50 || merge.Plugins["pilotfilterprobe_match_none"].Integer != 0 {
		t.Fatalf("merged = %#v, %v", merge, err)
	}
	general := merge.Generalize()
	if general.Search != merge.Search || general.Numbers["status"][0] != 50 ||
		general.Numbers["reporter_id"][0] != 0 || general.Strings["category_id"][0] != "0" ||
		general.Strings["build"][0] != "0" || general.Relationship != -1 || general.RelatedIssue != 0 ||
		general.Custom["20"].Type != CustomEnum || len(general.Custom["20"].Choices) != 0 || general.Custom["21"].DateOperator != 0 {
		t.Fatalf("generalized = %#v", general)
	}
	if with.Numbers["status"][0] != 10 || with.Numbers["reporter_id"][0] != 7 || working.Search != "" {
		t.Fatal("overlay changed a source filter")
	}
}

func TestCompatibilityFilterBoundary(t *testing.T) {
	config := filterFixtureConfig()
	for name, fields := range map[string]map[string][]string{
		"unknown":            {"unregistered": {"%zz"}},
		"malformed":          {"category_id": {"%zz"}},
		"repeated scalar":    {"per_page": {"1", "2"}},
		"conflicting list":   {"status": {"10"}, "status[]": {"10"}},
		"bad custom options": {"custom_field_20": {"Archived"}},
		"bad enum":           {"resolution": {"bad"}},
		"oversize page":      {"per_page": {"10001"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := config.Overlay(config.Defaults(false), fields, false); !errors.Is(err, ErrInvalidFilter) {
				t.Fatalf("error = %v, want invalid issue filter", err)
			}
		})
	}
	for _, size := range []string{"0", "-1", "-2"} {
		value, err := config.Overlay(config.Defaults(false), map[string][]string{"per_page": {size}}, false)
		want := 0
		if size == "-2" {
			want = 2
		}
		if err != nil || value.PageSize != want {
			t.Fatalf("per_page %s = %d, %v", size, value.PageSize, err)
		}
	}
}
