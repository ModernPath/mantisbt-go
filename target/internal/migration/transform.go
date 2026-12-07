package migration

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// Exception reasons recorded by transform version 1. SR-381
const (
	ReasonUnmappedEnum     = "unmapped enum"
	ReasonUnmappedActor    = "unmapped actor"
	ReasonMissingReference = "missing reference"
	ReasonContentMismatch  = "content mismatch"
	ReasonOutsideDatabase  = "stored outside database"
	ReasonChangedAfterLoad = "changed after load"
	ReasonConflict         = "conflict"
	ReasonSelfRelationship = "self relationship"
	ReasonNoTargetProject  = "no target project"
	ReasonViewerDependent  = "viewer-dependent visibility"
)

// SR-379 c:9c887623 legacy status codes to Go status words.
var issueStatus = map[int64]string{10: "new", 20: "new", 30: "new", 40: "new", 50: "in-progress", 80: "resolved", 90: "closed"}

// SR-379 c:9c887623 legacy resolution codes 10 to 90 (filter_predicates.go).
var issueResolution = map[int64]string{
	10: "open", 20: "fixed", 30: "reopened", 40: "unable-to-reproduce", 50: "not-fixable",
	60: "duplicate", 70: "no-change-required", 80: "suspended", 90: "wont-fix",
}

// visibility maps a legacy view state. SR-379 c:9c887623, c:5774cc0e
func visibility(code int64) (string, bool) {
	switch code {
	case 10:
		return "public", true
	case 50:
		return "private", true
	}
	return "", false
}

// SR-379 c:5774cc0e legacy access levels kept as role levels.
var roleLevels = map[int64]bool{10: true, 25: true, 40: true, 55: true, 70: true, 90: true}

// History type constants of legacy core/constant_inc.php. SR-379 c:5774cc0e
var historyTypes = map[int64]string{
	0: "normal_type", 1: "issue_created", 2: "bugnote_added", 3: "bugnote_updated", 4: "bugnote_deleted",
	6: "description_updated", 7: "additional_info_updated", 8: "step_to_reproduce_updated",
	9: "file_added", 10: "file_deleted", 11: "bugnote_state_changed", 12: "bug_monitor",
	13: "bug_unmonitor", 14: "bug_deleted", 15: "bug_add_sponsorship", 16: "bug_update_sponsorship",
	17: "bug_delete_sponsorship", 18: "bug_add_relationship", 19: "bug_del_relationship",
	20: "bug_cloned_to", 21: "bug_created_from", 23: "bug_replace_relationship",
	24: "bug_paid_sponsorship", 25: "tag_attached", 26: "tag_detached", 27: "tag_renamed",
	28: "bug_revision_dropped", 29: "bugnote_revision_dropped", 100: "plugin_history",
}

// HistoryEventType is the Go event type of a legacy history type.
func HistoryEventType(code int64) (string, bool) {
	name, ok := historyTypes[code]
	return name, ok
}

// historyPlacement says where a legacy history event loads. The person's
// resolution of the plan review: note events (2, 3, 4, 11) load as note
// activity and file events (9, 10) as attachment activity with their note,
// so the Go history reader filters them by visible note; every other event
// whose legacy visibility depends on the viewer (core/history_api.php
// history_get_event_from_row) stays in the bundle and is not loaded.
type historyPlacement int

const (
	historyIssue historyPlacement = iota
	historyNote
	historyFile
	historyNotLoaded
)

// legacyStandardFields are the BugData fields legacy treats as standard
// columns (core/columns_api.php columns_get_standard); a NORMAL_TYPE change of
// any other field name is a custom field, whose visibility legacy checks per
// viewer.
var legacyStandardFields = map[string]bool{
	"id": true, "project_id": true, "reporter_id": true, "handler_id": true, "priority": true,
	"severity": true, "eta": true, "reproducibility": true, "status": true, "resolution": true,
	"projection": true, "category_id": true, "date_submitted": true, "last_updated": true,
	"os": true, "os_build": true, "platform": true, "version": true, "fixed_in_version": true,
	"target_version": true, "build": true, "view_state": true, "summary": true,
	"sponsorship_total": true, "due_date": true, "description": true,
	"steps_to_reproduce": true, "additional_information": true, "attachment_count": true,
	"bugnotes_count": true,
}

// Field changes legacy shows only above a configured threshold.
var thresholdFields = map[string]bool{"handler_id": true, "target_version": true, "due_date": true}

func placeHistory(code int64, field string) historyPlacement {
	switch code {
	case 2, 3, 4, 11:
		return historyNote
	case 9, 10:
		return historyFile
	case 12, 13, 18, 19, 23, 25, 26, 27, 28, 29:
		return historyNotLoaded
	case 0:
		if thresholdFields[field] || !legacyStandardFields[field] {
			return historyNotLoaded
		}
	}
	return historyIssue
}

// epoch converts legacy epoch seconds to their UTC instant.
func epoch(seconds int64) time.Time { return time.Unix(seconds, 0).UTC() }

// field accessors over a decoded or extracted row.
func (r Row) Int(name string) (int64, error) {
	switch value := r[name].(type) {
	case json.Number:
		return value.Int64()
	case int64:
		return value, nil
	case int:
		return int64(value), nil
	case int32:
		return int64(value), nil
	case int16:
		return int64(value), nil
	case float64:
		return int64(value), nil
	case string:
		return strconv.ParseInt(value, 10, 64)
	case nil:
		return 0, fmt.Errorf("field %s is empty", name)
	}
	return 0, fmt.Errorf("field %s is not a number", name)
}

func (r Row) Text(name string) string {
	switch value := r[name].(type) {
	case string:
		return value
	case nil:
		return ""
	case json.Number:
		return value.String()
	}
	return fmt.Sprint(r[name])
}

func (r Row) Bool(name string) bool {
	switch value := r[name].(type) {
	case bool:
		return value
	case string:
		return value == "true" || value == "t" || value == "1"
	}
	number, err := r.Int(name)
	return err == nil && number != 0
}

func (r Row) Has(name string) bool { return r[name] != nil }
