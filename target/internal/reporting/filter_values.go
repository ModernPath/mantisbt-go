package reporting

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

type filterInput struct {
	values map[string][]string
	used   int
	err    error
}

func (in *filterInput) get(name string, list bool) ([]string, bool) {
	raw, present := in.values[name]
	array, hasArray := in.values[name+"[]"]
	if hasArray && list {
		if present {
			in.err = ErrInvalidFilter
		}
		raw, present = array, true
	}
	if !present {
		return nil, false
	}
	in.used++
	if len(raw) == 0 || !list && len(raw) != 1 {
		in.err = ErrInvalidFilter
		return nil, false
	}
	values := make([]string, len(raw))
	for i, value := range raw {
		decoded, err := decodeFilterValue(value)
		if err != nil {
			in.err = err
		}
		values[i] = decoded
	}
	return values, true
}

func (in *filterInput) value(name string) (string, bool) {
	values, present := in.get(name, false)
	if !present {
		return "", false
	}
	return values[0], true
}

func (in *filterInput) text(name string, dest *string) {
	if value, present := in.value(name); present {
		*dest = value
	}
}

func (in *filterInput) number(name string, dest *int64) {
	if value, present := in.value(name); present {
		number, err := signedFilterInt(value)
		if err != nil {
			in.err = err
		}
		*dest = number
	}
}

func (in *filterInput) boolean(name string, dest *bool) {
	if value, present := in.value(name); present {
		parsed, err := filterBool(value)
		if err != nil {
			in.err = err
		}
		*dest = parsed
	}
}

func (in *filterInput) pageSize(dest *int) {
	var number int64 = int64(*dest)
	in.number("per_page", &number)
	switch {
	case number == -1:
		number = 0
	case number < 0:
		number = -number
	}
	if number > maxFilterPage {
		in.err = ErrInvalidFilter
	}
	*dest = int(number)
}

func (in *filterInput) dates(enabled, prefix string, dates *DateSelector, zone *time.Location) {
	in.boolean(enabled, &dates.Enabled)
	for suffix, dest := range map[string]*int{
		"start_year": &dates.StartYear, "end_year": &dates.EndYear,
		"start_month": &dates.StartMonth, "end_month": &dates.EndMonth,
		"start_day": &dates.StartDay, "end_day": &dates.EndDay,
	} {
		value := int64(*dest)
		in.number(prefix+suffix, &value)
		*dest = int(value)
	}
	if dates.Enabled {
		if _, _, valid := dates.Bounds(zone); !valid {
			in.err = ErrInvalidFilter
		}
	}
}

func (in *filterInput) customDates(prefix string, value *CustomValue, zone *time.Location) {
	const (
		customDateBefore   = 4
		customDateAfter    = 6
		legacyLastSecond   = 86399
		legacyMaxTimestamp = 1<<31 - 1
	)
	var componentStart int64
	in.number(prefix+"_control", &value.DateOperator)
	if value.DateOperator < 0 || value.DateOperator > 7 {
		in.err = ErrInvalidFilter
	}
	var start, end DateSelector
	dateParts := false
	for suffix, dest := range map[string]*int{
		"_start_year": &start.StartYear, "_start_month": &start.StartMonth, "_start_day": &start.StartDay,
		"_end_year": &end.StartYear, "_end_month": &end.StartMonth, "_end_day": &end.StartDay,
	} {
		if _, present := in.values[prefix+suffix]; present {
			dateParts = true
			var number int64
			in.number(prefix+suffix, &number)
			*dest = int(number)
		}
	}
	if dateParts {
		if start.StartYear > 0 {
			d := time.Date(start.StartYear, time.Month(start.StartMonth), start.StartDay, 0, 0, 0, 0, zone)
			if d.Year() != start.StartYear || int(d.Month()) != start.StartMonth || d.Day() != start.StartDay {
				in.err = ErrInvalidFilter
			}
			componentStart = d.Unix()
			value.FirstTimestamp = componentStart
		}
		if end.EndYear > 0 {
			d := time.Date(end.EndYear, time.Month(end.EndMonth), end.EndDay, 0, 0, 0, 0, zone)
			if d.Year() != end.EndYear || int(d.Month()) != end.EndMonth || d.Day() != end.EndDay {
				in.err = ErrInvalidFilter
			}
			value.LastTimestamp = d.AddDate(0, 0, 1).Unix() - 1
		}
		// The legacy Before comparison is exclusive at midnight. After adds
		// one second to the stored start and then applies a strict comparison.
		switch {
		case start.StartYear > 0 && value.DateOperator == customDateBefore:
			value.FirstTimestamp, value.LastTimestamp = 1, componentStart
		case start.StartYear > 0 && value.DateOperator == customDateAfter:
			value.FirstTimestamp = componentStart + legacyLastSecond - 1
			value.LastTimestamp = legacyMaxTimestamp
		case componentStart != 0 && value.DateOperator != 2:
			value.LastTimestamp = time.Unix(componentStart, 0).In(zone).AddDate(0, 0, 1).Unix() - 1
		}
	}
	for name, dest := range map[string]*int64{
		"_start_timestamp": &value.FirstTimestamp, "_end_timestamp": &value.LastTimestamp,
	} {
		if raw, present := in.value(prefix + name); present {
			stamp, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				in.err = ErrInvalidFilter
			}
			*dest = stamp
		}
	}
	if value.DateOperator == 0 || value.DateOperator == 1 {
		value.FirstTimestamp, value.LastTimestamp = 0, 0
	}
}

// sortVectors keeps PHP-style array positions so an omitted direction vector
// cannot shift the following sort term. Indexed and list forms may not be mixed.
func (in *filterInput) sortVectors(name string, working bool) map[int][]string {
	values, unindexed := in.get(name, working)
	vectors := make(map[int][]string, len(values))
	for index, value := range values {
		vectors[index] = strings.Split(value, ",")
	}
	if !working {
		return vectors
	}
	for key, raw := range in.values {
		prefix, found := strings.CutPrefix(key, name+"[")
		indexText, closed := strings.CutSuffix(prefix, "]")
		if !found || !closed || indexText == "" {
			continue
		}
		index, err := strconv.Atoi(indexText)
		if err != nil || index < 0 || strconv.Itoa(index) != indexText {
			continue
		}
		in.used++
		if unindexed || len(raw) != 1 {
			in.err = ErrInvalidFilter
			continue
		}
		value, err := decodeFilterValue(raw[0])
		if err != nil {
			in.err = err
			continue
		}
		vectors[index] = strings.Split(value, ",")
	}
	return vectors
}

func sortTerms(columns, directions []string) []SortTerm {
	var terms []SortTerm
	for index, column := range columns[:min(len(columns), len(directions))] {
		if slices.Contains(sortableColumns, column) {
			terms = append(terms, SortTerm{Column: column, Ascending: directions[index] == "ASC"})
		}
	}
	return terms
}

func (in *filterInput) sorting(existing []SortTerm, search bool) []SortTerm {
	fields := in.sortVectors("sort", !search)
	directions := in.sortVectors("dir", !search)
	var normalized []SortTerm
	if search {
		dir := directions[0]
		if len(dir) == 0 {
			dir = []string{""}
		}
		// SR-128-0: temporary search pairs scalars and drops any unpaired column.
		normalized = sortTerms(fields[0], dir)
	} else {
		prepend, prependPresent := in.value("sort_add")
		prependDirection, _ := in.value("dir_add")
		switch {
		case len(fields) != 0:
			// SR-129-0: the working form pads omitted directions within each vector.
			var allColumns, allDirections []string
			for index := 0; index < len(fields); index++ {
				columns, present := fields[index]
				if !present {
					in.err = ErrInvalidFilter
					continue
				}
				dir := directions[index]
				allColumns = append(allColumns, columns...)
				allDirections = append(allDirections, dir...)
				for missing := len(columns) - len(dir); missing > 0; missing-- {
					allDirections = append(allDirections, "")
				}
			}
			normalized = sortTerms(allColumns, allDirections)
		case prependPresent:
			normalized = append(sortTerms([]string{prepend}, []string{prependDirection}), existing...)
		default:
			normalized = slices.Clone(existing)
		}
	}
	if len(normalized) == 0 {
		return []SortTerm{{Column: "last_updated"}}
	}

	seen := make(map[string]bool)
	out := normalized[:0]
	for _, term := range normalized {
		if !seen[term.Column] {
			out = append(out, term)
			seen[term.Column] = true
		}
	}
	return out
}

func scalarSelector(value string) string {
	switch value {
	case "any", "[any]":
		return "0"
	case "none", "[none]":
		return "-2"
	default:
		return value
	}
}

func (in *filterInput) numericList(name string, list bool) ([]int64, bool) {
	raw, present := in.get(name, list)
	values := make([]int64, len(raw))
	for i, value := range raw {
		var err error
		values[i], err = signedFilterInt(scalarSelector(value))
		if err != nil {
			in.err = err
		}
	}
	return values, present
}

func (in *filterInput) plugin(name string, current PluginValue, registered PluginRegistration) PluginValue {
	value := current
	switch registered.Default.Type {
	case PluginString:
		in.text(name, &value.String)
	case PluginInteger:
		in.number(name, &value.Integer)
	case PluginBoolean:
		in.boolean(name, &value.Boolean)
	case PluginStrings:
		if values, present := in.get(name, true); present {
			value.Strings = values
		}
	case PluginIntegers:
		if values, present := in.numericList(name, true); present {
			value.Numbers = values
		}
	default:
		in.err = ErrInvalidFilter
	}
	if registered.Validate == nil || !registered.Validate(value) {
		return registered.Default
	}
	return value
}

// Overlay receives decoded names and still URL-encoded values. The compatibility
// boundary refuses unsupported fields and never changes the source snapshot.
func (c FilterConfig) Overlay(base CompatibilityFilter, fields map[string][]string, search bool) (CompatibilityFilter, error) {
	out := base.Clone()
	in := filterInput{values: fields}
	for _, name := range numericSelectors {
		if search && name == "reproducibility" {
			continue
		}
		list := name != "hide_status" && (search || name != "view_state")
		if values, present := in.numericList(name, list); present {
			if name == "view_state" {
				values = values[:1]
				if values[0] != 0 && values[0] != 10 && values[0] != 50 {
					in.err = ErrInvalidFilter
				}
			}
			out.Numbers[name] = values
		}
	}
	for _, name := range stringSelectors {
		if values, present := in.get(name, true); present {
			for i := range values {
				values[i] = scalarSelector(values[i])
			}
			out.Strings[name] = values
		}
	}
	in.text("search", &out.Search)
	in.text("tag_string", &out.TagString)
	in.number("tag_select", &out.TagSelect)
	in.number("match_type", &out.MatchType)
	in.number("relationship_bug", &out.RelatedIssue)
	in.number("relationship_type", &out.Relationship)
	in.boolean("sticky", &out.Sticky)
	in.pageSize(&out.PageSize)
	highlight := int64(out.Highlight)
	in.number("highlight_changed", &highlight)
	if highlight != -1 {
		out.Highlight = int(highlight)
	}
	if !search {
		if raw, present := in.value("view_type"); present {
			if raw != string(FilterSimple) && raw != string(FilterAdvanced) {
				in.err = ErrInvalidFilter
			}
			out.View = c.selectedView(FilterView(raw))
		}
	}
	in.dates("filter_by_date", "", &out.Submitted, c.location())
	in.dates("filter_by_last_updated_date", "last_updated_", &out.Updated, c.location())
	out.Sort = in.sorting(out.Sort, search)
	c.normalizeStatuses(&out)
	if out.RelatedIssue < 0 && out.RelatedIssue != NoneSelector {
		out.RelatedIssue = AnySelector
	}
	if out.Relationship < -2 || out.Relationship > 4 {
		in.err = ErrInvalidFilter
	}
	for name, registered := range c.Registrations {
		out.Plugins[name] = in.plugin(name, out.Plugins[name], registered)
	}
	for name, registered := range c.CustomFields {
		prefix := "custom_field_" + name
		value := out.Custom[name]
		if registered.Type == CustomDate {
			in.customDates(prefix, &value, c.location())
		} else if values, present := in.get(prefix, true); present {
			for _, item := range values {
				if registered.Type == CustomEnum && item != "0" && item != "-2" && !slices.Contains(registered.Options, item) {
					in.err = ErrInvalidFilter
				}
			}
			value.Choices = values
		}
		out.Custom[name] = value
	}
	if in.err != nil || in.used != len(fields) || out.MatchType < 0 || out.MatchType > 1 {
		return CompatibilityFilter{}, ErrInvalidFilter
	}
	return out, nil
}
