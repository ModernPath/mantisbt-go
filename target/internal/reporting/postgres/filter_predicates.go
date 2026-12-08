package postgres

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/reporting"
)

type filterPredicate struct {
	next int
	args []any
}

func (b *filterPredicate) bind(value any) string {
	arg := fmt.Sprintf("$%d", b.next+len(b.args))
	b.args = append(b.args, value)
	return arg
}

func combine(operator string, parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, operator) + ")"
}

// SR-128-0: canonical UUID lookup and the ordinary literal text comparison
// share the queue's authorized input and snapshot.
func ordinaryPredicate(filter reporting.OrdinaryFilter, next int) (string, []any) {
	b := filterPredicate{next: next}
	var conditions []string
	if filter.Status != "" {
		conditions = append(conditions, "i.status="+b.bind(filter.Status))
	}
	if filter.Category != "" {
		conditions = append(conditions, "COALESCE(c.name,'')="+b.bind(filter.Category))
	}
	if filter.Severity != "" {
		conditions = append(conditions, "i.severity::text="+b.bind(filter.Severity))
	}
	if id.IsCanonical(filter.Query) {
		conditions = append(conditions, "i.id="+b.bind(filter.Query)+"::uuid")
	} else {
		columns := []string{"i.id::text", "i.summary", "i.description", "COALESCE(c.name,'')"}
		for _, word := range strings.Fields(filter.Query) {
			arg := b.bind(word)
			parts := make([]string, len(columns))
			for index, column := range columns {
				parts[index] = "strpos(lower(" + column + " COLLATE \"und-x-icu\"),lower(" + arg +
					"::text COLLATE \"und-x-icu\"))>0"
			}
			conditions = append(conditions, combine(" OR ", parts))
		}
	}
	return combine(" AND ", conditions), b.args
}

const (
	legacyStatus = `COALESCE(i.legacy_status, CASE i.status WHEN 'new' THEN 10
		WHEN 'in-progress' THEN 50 WHEN 'resolved' THEN 80 WHEN 'closed' THEN 90 END)`
	legacyResolution = `COALESCE(i.legacy_resolution, CASE i.resolution WHEN 'open' THEN 10
		WHEN 'fixed' THEN 20 WHEN 'reopened' THEN 30 WHEN 'unable-to-reproduce' THEN 40
		WHEN 'not-fixable' THEN 50 WHEN 'duplicate' THEN 60 WHEN 'no-change-required' THEN 70
		WHEN 'suspended' THEN 80 WHEN 'wont-fix' THEN 90 END)`
	owningPolicy = ` LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text`
)

type PredicateExtension func(reporting.PluginValue, func(any) string) string

type compatibilityPredicate struct {
	filterPredicate
	notes string
}

func (b *compatibilityPredicate) notesExist(where string) string {
	return `EXISTS (SELECT 1 FROM (SELECT 1) base` + owningPolicy +
		` LEFT JOIN LATERAL (` + b.notes + `) n ON true WHERE ` + where + ")"
}

func (b *compatibilityPredicate) legacySearch(query string) string {
	var conditions []string
	for _, term := range reporting.LegacySearchTerms(query) {
		arg := b.bind("%" + term.Text + "%")
		matches := []string{
			"i.summary LIKE " + arg, "i.description LIKE " + arg, "i.steps LIKE " + arg,
			"i.additional_information LIKE " + arg, "n.note LIKE " + arg,
		}
		if term.Numeric {
			alias := b.bind(term.Alias)
			matches = append(matches, "COALESCE(i.legacy_issue_id="+alias+"::bigint,false)", "n.legacy_note_id="+alias+"::bigint")
		}
		condition := combine(" OR ", matches)
		if term.Negate {
			condition = "NOT " + condition
		}
		conditions = append(conditions, condition)
	}
	return combine(" AND ", conditions)
}

func activeNumbers(values []int64) bool {
	return len(values) != 0 && !slices.Contains(values, reporting.AnySelector)
}

func activeStrings(values []string) bool {
	if len(values) == 0 {
		return false
	}
	for _, value := range values {
		if parsed, err := strconv.ParseFloat(value, 64); err == nil && parsed == 0 {
			return false
		}
	}
	return true
}

func (b *compatibilityPredicate) numberList(column string, values []int64) string {
	arg := b.bind(values)
	return column + "=ANY(" + arg + "::bigint[])"
}

func (b *compatibilityPredicate) stringList(column string, values []string) string {
	var fields []string
	for _, value := range values {
		if value == "-2" {
			fields = append(fields, "NULLIF("+column+",'') IS NULL")
		} else {
			fields = append(fields, column+"="+b.bind(value))
		}
	}
	return combine(" OR ", fields)
}

func (b *compatibilityPredicate) actors(column string, values []int64) string {
	var conditions []string
	var aliases []int64
	for _, value := range values {
		switch value {
		case -1:
			conditions = append(conditions, column+"=$1")
		case -2:
			conditions = append(conditions, "NULLIF("+column+",'') IS NULL")
		default:
			aliases = append(aliases, value)
		}
	}
	if len(aliases) > 0 {
		conditions = append(conditions, `EXISTS (SELECT 1 FROM legacy_actor_aliases actor_alias
			WHERE actor_alias.actor_id=`+column+
			" AND actor_alias.legacy_actor_id=ANY("+b.bind(aliases)+"::bigint[]))")
	}
	return combine(" OR ", conditions)
}

func scopedRole(threshold, fallback string) string {
	// Threshold identifiers and defaults are configuration in this package.
	value := "COALESCE((SELECT " + threshold + " FROM workspace_filter_policies WHERE scope=i.project_id::text)," + fallback + ")"
	return "(i.read_role >= " + value + " AND " + value + " IN (10,25,40,55,70))"
}

func (b *compatibilityPredicate) monitors(values []int64) string {
	visible := `SELECT 1 FROM issue_monitors monitor WHERE monitor.issue_id=i.id
		AND (monitor.actor_id=$1 OR ` + scopedRole("monitor_threshold", "25") + ")"
	nonempty := slices.DeleteFunc(slices.Clone(values), func(value int64) bool { return value == -2 })
	var options []string
	if len(nonempty) > 0 {
		options = append(options, "EXISTS ("+visible+" AND "+b.actors("monitor.actor_id", nonempty)+")")
	}
	if len(nonempty) != len(values) {
		options = append(options, "NOT EXISTS ("+visible+")")
	}
	return combine(" OR ", options)
}

func (b *compatibilityPredicate) relationship(kind, alias int64) string {
	if kind == -1 && alias == 0 {
		return ""
	}
	related := `SELECT 1 FROM issue_relationships edge JOIN authorized_issues endpoint ON endpoint.id=
		CASE WHEN edge.source_issue_id=i.id THEN edge.target_issue_id ELSE edge.source_issue_id END
		WHERE (edge.source_issue_id=i.id OR edge.target_issue_id=i.id)`
	if alias > 0 {
		aliasArg := b.bind(alias)
		related += " AND endpoint.legacy_issue_id=" + aliasArg
		guard := "EXISTS (SELECT 1 FROM authorized_issues sought WHERE sought.legacy_issue_id=" + aliasArg + ") AND "
		if kind == -2 {
			return "(" + guard + "i.legacy_issue_id IS DISTINCT FROM " + aliasArg + " AND NOT EXISTS (" + related + "))"
		}
		return "(" + guard + b.relationshipExists(related, kind, false) + ")"
	}
	return b.relationshipExists(related, kind, alias == -2 || kind == -2)
}

func (b *compatibilityPredicate) relationshipExists(query string, kind int64, negate bool) string {
	if kind >= 0 {
		complement := kind
		switch kind {
		case 0:
			complement = 4
		case 4:
			complement = 0
		case 2:
			complement = 3
		case 3:
			complement = 2
		}
		query += " AND ((edge.source_issue_id=i.id AND edge.relationship_type=" + b.bind(kind) +
			") OR (edge.target_issue_id=i.id AND edge.relationship_type=" + b.bind(complement) + "))"
	}
	if negate {
		return "NOT EXISTS (" + query + ")"
	}
	return "EXISTS (" + query + ")"
}

// tags resolves mapped names and IDs independently from the issue links.
// This preserves the legacy order of name groups and the numeric selector.
func (b *compatibilityPredicate) tags(text string, selected int64, delimiter, projectSelection string, matchWhenInactive bool) string {
	text = strings.TrimSpace(text)
	if text == "" && selected <= 0 {
		return ""
	}
	if delimiter == "" {
		delimiter = ","
	}
	var mandatory, any, excluded []string
	for _, raw := range strings.Split(text, delimiter) {
		token := strings.TrimSpace(raw)
		if token == "" || token == "+" || token == "-" {
			continue
		}
		switch token[0] {
		case '+':
			mandatory = append(mandatory, strings.TrimSpace(token[1:]))
		case '-':
			excluded = append(excluded, strings.TrimSpace(token[1:]))
		default:
			any = append(any, token)
		}
	}
	permission := scopedRole("tag_threshold", "25")
	catalog := func(where string) string {
		return "EXISTS (SELECT 1 FROM issue_tags tag WHERE " + where + ")"
	}
	linked := func(where string) string {
		return "EXISTS (SELECT 1 FROM issue_tag_links link JOIN issue_tags tag ON tag.legacy_tag_id=link.legacy_tag_id" +
			" WHERE link.issue_id=i.id AND " + combine(" AND ", []string{permission, where}) + ")"
	}
	nameList := func(names []string) string {
		return "tag.name=ANY(" + b.bind(names) + "::text[])"
	}
	var requested, conditions, options []string
	if len(mandatory) > 0 {
		requested = append(requested, catalog(nameList(mandatory)))
		for _, tag := range mandatory {
			selector := "tag.name=" + b.bind(tag)
			conditions = append(conditions, "(NOT "+catalog(selector)+" OR "+linked(selector)+")")
		}
	}
	var optionalKnown []string
	if len(any) > 0 {
		selector := nameList(any)
		known := catalog(selector)
		optionalKnown = append(optionalKnown, known)
		options = append(options, linked(selector))
		if len(mandatory) > 0 {
			options = append(options, "("+known+" AND "+linked(nameList(mandatory))+")")
		}
	}
	if selected > 0 {
		selector := "tag.legacy_tag_id=" + b.bind(selected)
		optionalKnown = append(optionalKnown, catalog(selector))
		options = append(options, linked(selector))
	}
	if len(options) > 0 {
		known := combine(" OR ", optionalKnown)
		requested = append(requested, known)
		conditions = append(conditions, "(NOT "+known+" OR "+combine(" OR ", options)+")")
	}
	if len(excluded) > 0 {
		selector := nameList(excluded)
		requested = append(requested, catalog(selector))
		conditions = append(conditions, "NOT "+linked(selector))
	}
	if len(conditions) == 0 {
		return ""
	}

	// Start from the Projects snapshot that authorized the issue relation,
	// including accessible projects with zero matching issues.
	viewableProjects := "SELECT 1 FROM jsonb_to_recordset($3::jsonb) AS i(project_id uuid,read_role smallint) WHERE " + permission
	if projectSelection != "" {
		viewableProjects += " AND " + projectSelection
	}
	inactive := "TRUE"
	if !matchWhenInactive {
		inactive = "FALSE"
	}
	return "(CASE WHEN EXISTS (" + viewableProjects + ") AND " + combine(" OR ", requested) +
		" THEN " + combine(" AND ", conditions) + " ELSE " + inactive + " END)"
}

func (b *compatibilityPredicate) custom(name string, value reporting.CustomValue) string {
	if value.Type == reporting.CustomDate && value.DateOperator == 0 ||
		value.Type != reporting.CustomDate && !activeStrings(value.Choices) {
		return ""
	}
	field, err := strconv.ParseInt(name, 10, 32)
	if err != nil || field <= 0 {
		return "FALSE"
	}
	var predicate string
	switch value.Type {
	case reporting.CustomDate:
		switch value.DateOperator {
		case 1:
			predicate = "COALESCE(cf.epoch_date,0)=0"
		case 3:
			predicate = "cf.epoch_date<=" + b.bind(value.LastTimestamp)
		case 4:
			predicate = "cf.epoch_date<>0 AND cf.epoch_date<" + b.bind(value.LastTimestamp)
		case 6:
			if value.FirstTimestamp == math.MaxInt64 {
				return "FALSE"
			}
			predicate = "cf.epoch_date>" + b.bind(value.FirstTimestamp+1)
		case 7:
			predicate = "cf.epoch_date>=" + b.bind(value.FirstTimestamp)
		default:
			predicate = "cf.epoch_date BETWEEN " + b.bind(value.FirstTimestamp) + " AND " + b.bind(value.LastTimestamp)
		}
	case reporting.CustomText:
		predicate = b.stringList("cf.value", value.Choices)
	case reporting.CustomEnum:
		const stored = "COALESCE(cf.choices, ARRAY[NULLIF(cf.value,'')])"
		var conditions []string
		choices := slices.DeleteFunc(slices.Clone(value.Choices), func(v string) bool { return v == "-2" })
		if len(choices) != 0 {
			conditions = append(conditions, stored+" && "+b.bind(choices)+"::text[]")
		}
		if len(choices) != len(value.Choices) {
			conditions = append(conditions, "cardinality(array_remove("+stored+", NULL))=0")
		}
		predicate = combine(" OR ", conditions)
	default:
		return "FALSE"
	}
	return `EXISTS (SELECT 1 FROM issue_custom_filter_fields f
		LEFT JOIN issue_custom_filter_values cf ON cf.issue_id=i.id AND cf.legacy_field_id=f.legacy_field_id
		WHERE f.project_id=i.project_id AND f.legacy_field_id=` + b.bind(field) +
		" AND f.kind=" + b.bind(string(value.Type)) +
		" AND f.read_threshold IN (10,25,40,55,70) AND i.read_role>=f.read_threshold AND (" + predicate + "))"
}

func (b *compatibilityPredicate) projects(values []int64, scope string) string {
	if !activeNumbers(values) || scope == "" && slices.Contains(values, reporting.CurrentScope) {
		return ""
	}
	var conditions []string
	ids := slices.DeleteFunc(slices.Clone(values), func(value int64) bool { return value < 0 })
	if len(ids) != 0 {
		arg := b.bind(ids)
		conditions = append(conditions, `i.project_id IN (
			WITH RECURSIVE selected(id) AS (
				SELECT project.id FROM projects project WHERE project.legacy_project_id=ANY(`+arg+`::bigint[])
				UNION SELECT child.id FROM projects child JOIN selected ON child.parent_project_id=selected.id
			) SELECT id FROM selected)`)
	}
	if slices.Contains(values, reporting.CurrentScope) {
		conditions = append(conditions, "i.project_id="+b.bind(scope)+"::uuid")
	}
	if len(conditions) == 0 {
		return "FALSE"
	}
	return combine(" OR ", conditions)
}

func (b *compatibilityPredicate) date(column string, date reporting.DateSelector, zone *time.Location) string {
	start, end, valid := date.Bounds(zone)
	if date.Enabled && !valid {
		return "FALSE"
	}
	if !valid {
		return ""
	}
	return "(" + column + ">=" + b.bind(start) + " AND " + column + "<" + b.bind(end) + ")"
}

func (b *compatibilityPredicate) status(values, hidden []int64, view reporting.FilterView) string {
	var conditions []string
	if activeNumbers(values) {
		conditions = append(conditions, b.numberList(legacyStatus, values))
	}
	if len(hidden) > 0 && hidden[0] > 0 {
		if view == reporting.FilterAdvanced && activeNumbers(values) {
			narrowed := slices.DeleteFunc(slices.Clone(values), func(status int64) bool { return status >= hidden[0] })
			if len(narrowed) == 0 {
				return conditions[0]
			}
		}
		conditions = append(conditions, legacyStatus+"<"+b.bind(hidden[0]))
	}
	return combine(" AND ", conditions)
}

func actorSortLabel(actor, labels string) string {
	// The legacy English fallback uses the prior numeric actor ID if it is known.
	return "COALESCE(" + labels + " ->> " + actor + ", (SELECT 'user' || actor_alias.legacy_actor_id::text" +
		" FROM legacy_actor_aliases actor_alias WHERE actor_alias.actor_id=" + actor + "), 'user')"
}

func compatibleOrder(terms []reporting.SortTerm, actorLabels string) string {
	columns := map[string]string{
		"id": "i.legacy_issue_id", "project_id": "p.name", "reporter_id": actorSortLabel("i.reporter_id", actorLabels),
		// EC-5: hidden and unassigned handlers both have a NULL sort key.
		"handler_id": "CASE WHEN i.assignee_id IS NOT NULL AND (" + scopedRole("handler_threshold", "25") +
			" OR i.assignee_id=$1) THEN " + actorSortLabel("i.assignee_id", actorLabels) + " END",
		"category_id": "c.name",
		"priority":    "i.priority", "severity": "i.severity", "reproducibility": "i.reproducibility",
		"status": legacyStatus, "resolution": legacyResolution, "date_submitted": "i.created_at",
		"last_updated": "i.updated_at", "summary": "i.summary", "view_state": "i.visibility",
		"projection": "i.projection", "build": "i.build", "version": "i.version",
		"fixed_in_version": "i.fixed_in_version", "target_version": "i.target_version",
		"profile_id": "i.profile_id", "platform": "i.platform", "os": "i.os", "os_build": "i.os_build",
	}
	var sort []string
	for _, term := range terms {
		column, found := columns[term.Column]
		if !found {
			continue
		}
		direction := " DESC"
		if term.Ascending {
			direction = " ASC"
		}
		sort = append(sort, column+direction+" NULLS LAST")
	}
	if len(sort) == 0 {
		return "i.updated_at DESC"
	}
	return strings.Join(sort, ",")
}

// SR-128-0, SR-129-0: authorization, selected scope and date boundaries remain
// fixed constraints. Optional selectors have legacy Match All/Any semantics.
func buildCompatibilityPredicate(filter reporting.CompatibilityFilter, scope string, next int, notes, tagDelimiter string, zone *time.Location, plugins map[string]PredicateExtension) (string, []any) {
	b := compatibilityPredicate{filterPredicate: filterPredicate{next: next}, notes: notes}
	var fixed, optional []string
	add := func(to *[]string, condition string) {
		if condition != "" {
			*to = append(*to, condition)
		}
	}
	projectSelection := b.projects(filter.Numbers["project_id"], scope)
	add(&fixed, projectSelection)
	add(&fixed, b.date("i.created_at", filter.Submitted, zone))
	add(&fixed, b.date("i.updated_at", filter.Updated, zone))
	add(&optional, b.status(filter.Numbers["status"], filter.Numbers["hide_status"], filter.View))
	for _, field := range []struct{ name, column string }{
		{"severity", "i.severity"}, {"projection", "i.projection"}, {"reproducibility", "i.reproducibility"},
		{"priority", "i.priority"}, {"profile_id", "COALESCE(i.profile_id,-2)"}, {"resolution", legacyResolution},
		{"view_state", "CASE i.visibility WHEN 'public' THEN 10 WHEN 'private' THEN 50 END"},
	} {
		if values := filter.Numbers[field.name]; activeNumbers(values) {
			add(&optional, b.numberList(field.column, values))
		}
	}
	for _, field := range []struct{ name, column string }{
		{"category_id", "c.name"}, {"build", "i.build"}, {"version", "i.version"},
		{"fixed_in_version", "i.fixed_in_version"}, {"target_version", "i.target_version"},
		{"platform", "i.platform"}, {"os", "i.os"}, {"os_build", "i.os_build"},
	} {
		if values := filter.Strings[field.name]; activeStrings(values) {
			add(&optional, b.stringList(field.column, values))
		}
	}
	if values := filter.Numbers["reporter_id"]; activeNumbers(values) {
		add(&optional, b.actors("i.reporter_id", values))
	}
	if values := filter.Numbers["handler_id"]; activeNumbers(values) {
		add(&optional, "(("+scopedRole("handler_threshold", "25")+" OR i.assignee_id=$1) AND "+b.actors("i.assignee_id", values)+")")
	}
	if values := filter.Numbers["monitor_user_id"]; activeNumbers(values) {
		add(&optional, b.monitors(values))
	}
	notePerson := filter.Numbers["note_user_id"]
	if activeNumbers(notePerson) {
		add(&optional, b.actors("n.author_id", notePerson))
	}
	textPredicate := b.legacySearch(filter.Search)
	add(&optional, textPredicate)
	add(&optional, b.relationship(filter.Relationship, filter.RelatedIssue))
	customNames := make([]string, 0, len(filter.Custom))
	for name := range filter.Custom {
		customNames = append(customNames, name)
	}
	slices.Sort(customNames)
	for _, name := range customNames {
		add(&optional, b.custom(name, filter.Custom[name]))
	}
	pluginNames := make([]string, 0, len(filter.Plugins))
	for name := range filter.Plugins {
		pluginNames = append(pluginNames, name)
	}
	slices.Sort(pluginNames)
	for _, name := range pluginNames {
		if function := plugins[name]; function != nil {
			add(&optional, function(filter.Plugins[name], b.bind))
		}
	}
	ignoredTagMatches := filter.MatchType != 1 || len(optional) == 0
	add(&optional, b.tags(filter.TagString, filter.TagSelect, tagDelimiter, projectSelection, ignoredTagMatches))
	operator := " AND "
	if filter.MatchType == 1 {
		operator = " OR "
	}
	where := combine(operator, optional)
	if textPredicate != "" || activeNumbers(notePerson) {
		if notes == "" {
			return "FALSE", nil
		}
		where = b.notesExist(where)
	}
	add(&fixed, where)
	return combine(" AND ", fixed), b.args
}
