package app

import (
	"slices"
	"time"

	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/reporting"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

// PilotCompatibility registers the bounded filter extensions available in this
// installation. Browser values select typed inputs to these startup predicates.
func PilotCompatibility(pageSize int, sticky bool) (reporting.FilterConfig, reportingpostgres.CompatibilityProvider) {
	const probe = "pilotfilterprobe_match_none"
	config := reporting.FilterConfig{
		PageSize: pageSize, Sticky: sticky, DefaultView: reporting.FilterAdvanced,
		Highlight: 6,
		Location:  time.UTC,
		CustomFields: map[string]reporting.CustomRegistration{
			"94101": {Type: reporting.CustomText},
			"94102": {Type: reporting.CustomText},
			"94103": {Type: reporting.CustomDate},
			"94111": {Type: reporting.CustomEnum, Options: []string{"Blue", "Bluegill", "Green"}},
			"94112": {Type: reporting.CustomEnum, Options: []string{"Blue", "Green"}},
			"94113": {Type: reporting.CustomEnum, Options: []string{"Blue", "Green"}},
		},
		Registrations: map[string]reporting.PluginRegistration{
			probe: {
				Default:  reporting.PluginValue{Type: reporting.PluginInteger},
				Validate: func(value reporting.PluginValue) bool { return value.Integer == 0 || value.Integer == 1 },
			},
		},
	}
	provider := reportingpostgres.CompatibilityProvider{
		Config: config, VisibleNotes: issuepostgres.VisibleIssueNotes,
		Plugins: map[string]reportingpostgres.PredicateExtension{
			probe: func(value reporting.PluginValue, bind func(any) string) string {
				if value.Integer == 1 {
					return "1 = " + bind(0) + "::integer"
				}
				return ""
			},
		},
	}
	return config, provider
}

// EnablePilotTypedFilterProbe opts the disposable application into the
// synthetic typed-hook comparison fixture.
func EnablePilotTypedFilterProbe(config *reporting.FilterConfig, provider *reportingpostgres.CompatibilityProvider) {
	const prefix = "pilottypedfilterprobe_"
	type fixturePlugin struct {
		registration reporting.PluginRegistration
		predicate    reportingpostgres.PredicateExtension
	}
	byText := map[string][]int32{"quartz": {701, 703}, "granite": {702}}
	byTextList := map[string][]int32{"0": nil, "north": {701, 702}, "south": {703}}
	byNumber := map[int64][]int32{0: nil, 11: {701}, 22: {702}, 33: {703}}
	plugins := map[string]fixturePlugin{
		"text": {
			registration: reporting.PluginRegistration{
				Default: reporting.PluginValue{Type: reporting.PluginString, String: "granite"},
				Validate: func(value reporting.PluginValue) bool {
					_, valid := byText[value.String]
					return valid
				},
			},
			predicate: func(value reporting.PluginValue, bind func(any) string) string {
				return filterProbeIssues(byText[value.String], bind)
			},
		},
		"flag": {
			registration: reporting.PluginRegistration{
				Default:  reporting.PluginValue{Type: reporting.PluginBoolean, Boolean: true},
				Validate: func(value reporting.PluginValue) bool { return value.Type == reporting.PluginBoolean },
			},
			predicate: func(value reporting.PluginValue, bind func(any) string) string {
				if value.Boolean {
					return filterProbeIssues([]int32{702, 703}, bind)
				}
				return filterProbeIssues([]int32{701, 702}, bind)
			},
		},
		"text_list": {
			registration: reporting.PluginRegistration{
				Default: reporting.PluginValue{Type: reporting.PluginStrings, Strings: []string{"0"}},
				Validate: func(value reporting.PluginValue) bool {
					return validProbeOptions(byTextList, value.Strings)
				},
			},
			predicate: func(value reporting.PluginValue, bind func(any) string) string {
				return filterProbeList(byTextList, value.Strings, "0", bind)
			},
		},
		"number_list": {
			registration: reporting.PluginRegistration{
				Default: reporting.PluginValue{Type: reporting.PluginIntegers, Numbers: []int64{0}},
				Validate: func(value reporting.PluginValue) bool {
					return validProbeOptions(byNumber, value.Numbers)
				},
			},
			predicate: func(value reporting.PluginValue, bind func(any) string) string {
				return filterProbeList(byNumber, value.Numbers, int64(0), bind)
			},
		},
	}
	for name, plugin := range plugins {
		config.Registrations[prefix+name] = plugin.registration
		provider.Plugins[prefix+name] = plugin.predicate
	}
	provider.Config = *config
}

func validProbeOptions[T comparable](options map[T][]int32, values []T) bool {
	for _, value := range values {
		if _, ok := options[value]; !ok {
			return false
		}
	}
	return true
}

func filterProbeList[T comparable](options map[T][]int32, values []T, anyValue T, bind func(any) string) string {
	if len(values) == 0 || slices.Contains(values, anyValue) {
		return ""
	}
	var issueIDs []int32
	for _, value := range values {
		issueIDs = append(issueIDs, options[value]...)
	}
	return filterProbeIssues(issueIDs, bind)
}

func filterProbeIssues(ids []int32, bind func(any) string) string {
	return "COALESCE(i.legacy_issue_id=ANY(" + bind(ids) + "::integer[]),false)"
}
