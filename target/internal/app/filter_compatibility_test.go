package app

import (
	"slices"
	"testing"

	"mantisbtmodern.local/pilot/internal/reporting"
)

// SR-129-0: the deployed default installation recognizes the bounded synthetic
// text, date, and selection fields used by the retained Generalize captures.
func TestPilotCompatibilityCustomRegistrations(t *testing.T) {
	config, _ := PilotCompatibility(20, false)
	choices := config.CustomFields["94111"]
	if choices.Type != reporting.CustomEnum || !slices.Equal(choices.Options, []string{"Blue", "Bluegill", "Green"}) {
		t.Fatalf("MULTILIST registration = %#v", choices)
	}
	for name, kind := range map[string]reporting.CustomType{
		"94101": reporting.CustomText, "94102": reporting.CustomText, "94103": reporting.CustomDate,
		"94112": reporting.CustomEnum, "94113": reporting.CustomEnum,
	} {
		if got := config.Defaults(false).Custom[name].Type; got != kind {
			t.Fatalf("default custom field %s type = %q, want %q", name, got, kind)
		}
	}
	selected, err := config.Overlay(config.Defaults(false), map[string][]string{
		"custom_field_94111[]": {"Blue", "Green"},
	}, false)
	if err != nil || !slices.Equal(selected.Custom["94111"].Choices, []string{"Blue", "Green"}) {
		t.Fatalf("selected registered choices = %#v, %v", selected.Custom, err)
	}
	generalized := selected.Generalize()
	if len(generalized.Custom["94111"].Choices) != 0 || !slices.Equal(selected.Custom["94111"].Choices, []string{"Blue", "Green"}) {
		t.Fatalf("Generalize did not produce an independent cleared setting: %#v", generalized.Custom)
	}
}

// SR-128-0: verify default, valid, invalid and omitted-after-merge
// configurations for each startup-registered probe input.
func TestPilotTypedFilterProbeRegistrations(t *testing.T) {
	config, provider := PilotCompatibility(20, false)
	EnablePilotTypedFilterProbe(&config, &provider)
	const prefix = "pilottypedfilterprobe_"
	cases := []struct {
		name      string
		valid     []string
		invalid   []string
		wantValid reporting.PluginValue
	}{
		{"text", []string{"quartz"}, []string{"missing"}, reporting.PluginValue{Type: reporting.PluginString, String: "quartz"}},
		{"flag", []string{"0"}, []string{"missing"}, reporting.PluginValue{Type: reporting.PluginBoolean, Boolean: false}},
		{"text_list", []string{"north", "south"}, []string{"missing"}, reporting.PluginValue{Type: reporting.PluginStrings, Strings: []string{"north", "south"}}},
		{"number_list", []string{"11", "33"}, []string{"99"}, reporting.PluginValue{Type: reporting.PluginIntegers, Numbers: []int64{11, 33}}},
	}
	equal := func(left, right reporting.PluginValue) bool {
		return left.Type == right.Type && left.String == right.String && left.Boolean == right.Boolean &&
			left.Integer == right.Integer && slices.Equal(left.Strings, right.Strings) && slices.Equal(left.Numbers, right.Numbers)
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			key := prefix + test.name
			registered, ok := config.Registrations[key]
			if !ok || provider.Plugins[key] == nil {
				t.Fatalf("typed field %q is unavailable in active fixture configuration", key)
			}
			defaults := config.Defaults(true)
			filter, err := config.Overlay(defaults, map[string][]string{key: test.valid}, true)
			if err != nil || !equal(filter.Plugins[key], test.wantValid) {
				t.Fatalf("valid option = %#v, %v", filter.Plugins[key], err)
			}
			merged, err := config.Overlay(filter, map[string][]string{"search": {"quartz"}}, false)
			if err != nil || !equal(merged.Plugins[key], test.wantValid) {
				t.Fatalf("omitted option on merge = %#v, %v", merged.Plugins[key], err)
			}
			rejected, err := config.Overlay(defaults, map[string][]string{key: test.invalid}, true)
			if test.name == "flag" {
				if err != reporting.ErrInvalidFilter {
					t.Fatalf("invalid Boolean = %v, want invalid issue filter", err)
				}
			} else if err != nil || !equal(rejected.Plugins[key], registered.Default) {
				t.Fatalf("invalid option did not fall back = %#v, %v", rejected.Plugins[key], err)
			}
		})
	}
}
