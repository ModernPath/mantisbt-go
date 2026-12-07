package reporting

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	FilterVersion = 1
	AnySelector   = int64(0)
	NoneSelector  = int64(-2)
	CurrentScope  = int64(-3)
	maxFilterPage = 10000
)

type FilterPermissions struct {
	Persistent bool
	Named      bool
	Summary    bool
	Export     bool
}

var (
	// ErrNamedViewExists indicates a duplicate named view for the same owner and scope.
	ErrNamedViewExists = errors.New("named view already exists")
	// ErrNamedViewInvalid indicates a blank or overlong named view name.
	ErrNamedViewInvalid = errors.New("named view name is invalid")
	// ErrNamedViewForbidden indicates the actor lacks permission to manage named views in the scope.
	ErrNamedViewForbidden = errors.New("named view operation forbidden")
	// ErrExportForbidden indicates the actor lacks CSV export permission in the scope.
	ErrExportForbidden = errors.New("csv export forbidden")
)

const maxNamedViewNameRunes = 64

// NamedView represents a persisted saved view definition.
// UR-285-0 / SR-342-0
type NamedView struct {
	ID       string
	OwnerID  string
	Scope    string
	Name     string
	IsPublic bool
	Filter   CompatibilityFilter
}

// NormalizeNamedViewName trims surrounding whitespace, strips control characters,
// and enforces non-empty length <= 64 runes.
// SR-342-0
func NormalizeNamedViewName(raw string) (string, error) {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, raw)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" || utf8.RuneCountInString(cleaned) > maxNamedViewNameRunes {
		return "", ErrNamedViewInvalid
	}
	return cleaned, nil
}

type SummaryCount struct {
	Status, Project               *string
	Open, Resolved, Closed, Total int64
}

// SummaryBreakdown holds status, project (with ID for drill-through), category, or severity counts.
// UR-298-0 / SR-360-0
type SummaryBreakdown struct {
	Dimension string // "status", "project", "category", "severity"
	Key       string
	Label     string
	Open      int64
	Resolved  int64
	Closed    int64
	Total     int64
}

type FilterView string

const (
	FilterSimple   FilterView = "simple"
	FilterAdvanced FilterView = "advanced"
)

type FilterConfig struct {
	PageSize      int
	Highlight     int
	HideStatus    int64
	StatusCodes   []int64
	Sticky        bool
	DefaultView   FilterView
	ForcedView    FilterView
	Clock         func() time.Time
	Location      *time.Location
	Registrations map[string]PluginRegistration
	CustomFields  map[string]CustomRegistration
}

type SortTerm struct {
	Column    string
	Ascending bool
}

type DateSelector struct {
	Enabled              bool
	StartYear, EndYear   int
	StartMonth, EndMonth int
	StartDay, EndDay     int
}

func (d DateSelector) Bounds(location *time.Location) (time.Time, time.Time, bool) {
	if !d.Enabled {
		return time.Time{}, time.Time{}, false
	}
	start := time.Date(d.StartYear, time.Month(d.StartMonth), d.StartDay, 0, 0, 0, 0, location)
	end := time.Date(d.EndYear, time.Month(d.EndMonth), d.EndDay, 0, 0, 0, 0, location)
	valid := d.StartYear > 0 && d.EndYear > 0 && d.StartYear <= 9999 && d.EndYear <= 9999 &&
		start.Year() == d.StartYear && int(start.Month()) == d.StartMonth && start.Day() == d.StartDay &&
		end.Year() == d.EndYear && int(end.Month()) == d.EndMonth && end.Day() == d.EndDay &&
		!end.Before(start)
	return start, end.AddDate(0, 0, 1), valid
}

type PluginType string

const (
	PluginString   PluginType = "string"
	PluginInteger  PluginType = "integer"
	PluginBoolean  PluginType = "boolean"
	PluginStrings  PluginType = "string-list"
	PluginIntegers PluginType = "integer-list"
)

type PluginValue struct {
	Type    PluginType
	String  string
	Integer int64
	Boolean bool
	Strings []string
	Numbers []int64
}

type PluginRegistration struct {
	Default  PluginValue
	Validate func(PluginValue) bool
}

type CustomType string

const (
	CustomText CustomType = "text"
	CustomEnum CustomType = "enum"
	CustomDate CustomType = "date"
)

type CustomRegistration struct {
	Type    CustomType
	Options []string
}

type CustomValue struct {
	Type           CustomType
	Choices        []string
	DateOperator   int64
	FirstTimestamp int64
	LastTimestamp  int64
}

// CompatibilityFilter is the persisted SR-129-0 value. Scope and source
// provenance are separate from submitted selectors.
type CompatibilityFilter struct {
	Version      int
	View         FilterView
	Search       string
	Numbers      map[string][]int64
	Strings      map[string][]string
	Plugins      map[string]PluginValue
	Custom       map[string]CustomValue
	Submitted    DateSelector
	Updated      DateSelector
	MatchType    int64
	Relationship int64
	RelatedIssue int64
	TagString    string
	TagSelect    int64
	PageSize     int
	Highlight    int
	Sticky       bool
	Sort         []SortTerm
}

var numericSelectors = []string{
	"project_id", "reporter_id", "handler_id", "severity", "projection", "reproducibility",
	"status", "resolution", "hide_status", "priority", "profile_id", "monitor_user_id", "note_user_id",
	"view_state",
}

var stringSelectors = []string{
	"category_id", "build", "version", "fixed_in_version", "target_version", "platform", "os", "os_build",
}

var sortableColumns = []string{
	"id", "project_id", "reporter_id", "handler_id", "priority", "severity", "reproducibility",
	"status", "resolution", "category_id", "date_submitted", "last_updated", "summary", "view_state",
	"projection", "build", "version", "fixed_in_version", "target_version", "profile_id", "platform",
	"os", "os_build",
}

func (c FilterConfig) location() *time.Location {
	if c.Location != nil {
		return c.Location
	}
	return time.UTC
}

func (c FilterConfig) selectedView(view FilterView) FilterView {
	if c.ForcedView != "" {
		return c.ForcedView
	}
	if view != "" {
		return view
	}
	if c.DefaultView != "" {
		return c.DefaultView
	}
	return FilterSimple
}

// Defaults keeps search's ANY overlay separate from a new working filter's CURRENT scope.
func (c FilterConfig) Defaults(search bool) CompatibilityFilter {
	now := time.Now()
	if c.Clock != nil {
		now = c.Clock()
	}
	now = now.In(c.location())
	date := DateSelector{StartYear: now.Year(), EndYear: now.Year(),
		StartMonth: int(now.Month()), EndMonth: int(now.Month()), StartDay: 1, EndDay: now.Day()}
	filter := CompatibilityFilter{
		Version: FilterVersion, View: c.selectedView(""), PageSize: c.PageSize, Highlight: c.Highlight,
		Sticky: c.Sticky, Relationship: -1, Submitted: date, Updated: date,
		Numbers: make(map[string][]int64), Strings: make(map[string][]string),
		Plugins: make(map[string]PluginValue), Custom: make(map[string]CustomValue),
		Sort: []SortTerm{{Column: "last_updated"}},
	}
	if filter.PageSize < 0 {
		filter.PageSize = 0
	}
	for _, field := range numericSelectors {
		filter.Numbers[field] = []int64{AnySelector}
	}
	for _, field := range stringSelectors {
		filter.Strings[field] = []string{"0"}
	}
	for name, registered := range c.Registrations {
		value := registered.Default
		value.Strings = slices.Clone(value.Strings)
		value.Numbers = slices.Clone(value.Numbers)
		filter.Plugins[name] = value
	}
	for name, registered := range c.CustomFields {
		filter.Custom[name] = CustomValue{Type: registered.Type}
	}
	filter.Numbers["project_id"] = []int64{CurrentScope}
	hideStatus := c.HideStatus
	if hideStatus == 0 {
		hideStatus = NoneSelector
	}
	filter.Numbers["hide_status"] = []int64{hideStatus}
	if search {
		filter.View = c.selectedView(FilterAdvanced)
		filter.Numbers["project_id"] = []int64{AnySelector}
		filter.Submitted = DateSelector{}
		filter.Updated = DateSelector{}
	} else if filter.View == FilterAdvanced {
		filter.Numbers["hide_status"] = []int64{NoneSelector}
	}
	return filter
}

func (f CompatibilityFilter) Clone() CompatibilityFilter {
	out := f
	out.Numbers = make(map[string][]int64, len(f.Numbers))
	for name, value := range f.Numbers {
		out.Numbers[name] = slices.Clone(value)
	}
	out.Strings = make(map[string][]string, len(f.Strings))
	for name, value := range f.Strings {
		out.Strings[name] = slices.Clone(value)
	}
	out.Plugins = make(map[string]PluginValue, len(f.Plugins))
	for name, value := range f.Plugins {
		value.Strings = slices.Clone(value.Strings)
		value.Numbers = slices.Clone(value.Numbers)
		out.Plugins[name] = value
	}
	out.Custom = make(map[string]CustomValue, len(f.Custom))
	for name, value := range f.Custom {
		value.Choices = slices.Clone(value.Choices)
		out.Custom[name] = value
	}
	out.Sort = slices.Clone(f.Sort)
	return out
}

// Generalize changes exactly the SR-129-0 selector set from the legacy action.
func (f CompatibilityFilter) Generalize() CompatibilityFilter {
	out := f.Clone()
	for _, name := range []string{"reporter_id", "handler_id", "priority", "monitor_user_id", "note_user_id"} {
		out.Numbers[name] = []int64{AnySelector}
	}
	for _, name := range []string{"category_id", "build", "version", "fixed_in_version", "target_version"} {
		out.Strings[name] = []string{"0"}
	}
	for name, value := range out.Custom {
		out.Custom[name] = CustomValue{Type: value.Type}
	}
	out.Relationship = -1
	out.RelatedIssue = AnySelector
	return out
}

func signedFilterInt(raw string) (int64, error) {
	value, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		return 0, ErrInvalidFilter
	}
	return value, nil
}

func filterBool(raw string) (bool, error) {
	switch strings.ToLower(raw) {
	case "1", "true", "on", "yes":
		return true, nil
	case "0", "false", "off", "no", "":
		return false, nil
	default:
		return false, ErrInvalidFilter
	}
}

func (c FilterConfig) Validate() error {
	if c.PageSize < 0 || c.PageSize > maxFilterPage || (c.DefaultView != "" && c.DefaultView != FilterSimple && c.DefaultView != FilterAdvanced) ||
		(c.ForcedView != "" && c.ForcedView != FilterSimple && c.ForcedView != FilterAdvanced) {
		return ErrInvalidFilter
	}
	for name, registration := range c.Registrations {
		if name == "" || registration.Validate == nil || !registration.Validate(registration.Default) {
			return fmt.Errorf("%w: invalid startup filter registration", ErrInvalidFilter)
		}
	}
	return nil
}

// normalizeStatuses records legacy advanced normalization in the saved state.
// Simple mode keeps a meaningful hide predicate unless it would remove all
// explicitly selected configured statuses.
func (c FilterConfig) normalizeStatuses(filter *CompatibilityFilter) {
	hidden := filter.Numbers["hide_status"]
	if len(hidden) == 0 || hidden[0] == NoneSelector {
		return
	}
	all := c.StatusCodes
	if len(all) == 0 {
		all = []int64{10, 20, 30, 40, 50, 80, 90}
	}
	selected := filter.Numbers["status"]
	var visible []int64
	if filter.View == FilterAdvanced {
		if slices.Contains(selected, AnySelector) {
			selected = all
		}
		for _, status := range selected {
			if status < hidden[0] {
				visible = append(visible, status)
			}
		}
		if len(visible) == 0 {
			visible = []int64{AnySelector}
		}
		filter.Numbers["hide_status"] = []int64{NoneSelector}
	} else {
		for _, status := range selected {
			if status < hidden[0] || !slices.Contains(all, status) {
				visible = append(visible, status)
			}
		}
		if len(visible) == 0 {
			visible = selected
			filter.Numbers["hide_status"] = []int64{NoneSelector}
		}
	}
	filter.Numbers["status"] = visible
}
