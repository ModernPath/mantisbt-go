// Package inventory holds the inventory of the legacy installation's scheduled
// entry points and extensions that is packaged in the artifact.
package inventory

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

//go:embed legacy-3c2f93d.json
var packaged []byte

// Row kinds and legacy states.
const (
	KindEntryPoint = "entry_point"
	KindPlugin     = "plugin"

	StateCLIEntry     = "cli_entry"
	StateEnabled      = "enabled"
	StateNotInstalled = "not_installed"
)

// Inventory is the packaged inventory of one legacy revision.
type Inventory struct {
	LegacyRevision string `json:"legacy_revision"`
	Rows           []Row  `json:"rows"`
}

// Row is one legacy scheduled entry point or plugin. Entry is its key, the
// legacy path at the pinned revision (`scripts/cronjob.php`,
// `plugins/<basename>`). The entry-point facts are pointers so that a missing
// value differs from 0 or an empty list.
type Row struct {
	Entry       string    `json:"entry"`
	Kind        string    `json:"kind"`
	LegacyState string    `json:"legacy_state"`
	IdleExit    *int      `json:"idle_exit,omitempty"`
	IdleOutput  *[]string `json:"idle_output,omitempty"`
	WebExit     *int      `json:"web_exit,omitempty"`
	WebOutput   *[]string `json:"web_output,omitempty"`
	Outcome     string    `json:"outcome"`
	Schedule    string    `json:"schedule"`
	Timezone    string    `json:"timezone"`
	Inputs      string    `json:"inputs"`
	Retry       string    `json:"retry"`
	SideEffects string    `json:"side_effects"`
	Owner       string    `json:"owner"`
	Disposition string    `json:"disposition"`
	LegacySrc   []string  `json:"legacy_source"`
	Notes       string    `json:"notes"`
}

// Load parses the inventory embedded in the artifact. It does not validate it.
func Load() (Inventory, error) {
	return Parse(packaged)
}

// Parse decodes an inventory document; unknown fields are refused.
func Parse(raw []byte) (Inventory, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var inv Inventory
	if err := decoder.Decode(&inv); err != nil {
		return Inventory{}, fmt.Errorf("inventory: %v", err)
	}
	return inv, nil
}

// Row returns the row with the given legacy-path key.
func (inv Inventory) Row(entry string) (Row, bool) {
	for _, row := range inv.Rows {
		if row.Entry == entry {
			return row, true
		}
	}
	return Row{}, false
}

// FieldError names the first row and field that fail validation.
type FieldError struct {
	Entry string
	Field string
}

func (e *FieldError) Error() string {
	return fmt.Sprintf("inventory row %s: %s", e.Entry, e.Field)
}

// Dispositions a row may have.
var dispositions = map[string]bool{"replace": true, "export": true, "retire": true}

// Validate returns the first failing row and field, or nil. A field is
// failing when it is blank or holds a tab or line break; an owner or a
// disposition in the `none (...)` form is no owner or disposition.
// SR-384 c:f0064c71 a row with a blank field, a disposition other than
// replace, export or retire, or no owner is refused.
func (inv Inventory) Validate() error {
	if blank(inv.LegacyRevision) {
		return &FieldError{Entry: "(inventory)", Field: "legacy_revision"}
	}
	if len(inv.Rows) == 0 {
		return &FieldError{Entry: "(inventory)", Field: "rows"}
	}
	seen := map[string]bool{}
	for i, row := range inv.Rows {
		entry := row.Entry
		if blank(entry) {
			entry = fmt.Sprintf("#%d", i+1)
		}
		if field := row.failingField(seen); field != "" {
			return &FieldError{Entry: entry, Field: field}
		}
		seen[row.Entry] = true
	}
	return nil
}

func (row Row) failingField(seen map[string]bool) string {
	if blank(row.Entry) || seen[row.Entry] {
		return "entry"
	}
	switch row.Kind {
	case KindEntryPoint:
		if row.LegacyState != StateCLIEntry {
			return "legacy_state"
		}
	case KindPlugin:
		if basename, ok := strings.CutPrefix(row.Entry, "plugins/"); !ok || blank(basename) || strings.Contains(basename, "/") {
			return "entry"
		}
		if row.LegacyState != StateEnabled && row.LegacyState != StateNotInstalled {
			return "legacy_state"
		}
	default:
		return "kind"
	}
	// Entry-point facts: required on an entry_point row, absent on a plugin row.
	entryPoint := row.Kind == KindEntryPoint
	for _, fact := range []struct {
		name    string
		present bool
		lines   *[]string
	}{
		{"idle_exit", row.IdleExit != nil, nil},
		{"idle_output", row.IdleOutput != nil, row.IdleOutput},
		{"web_exit", row.WebExit != nil, nil},
		{"web_output", row.WebOutput != nil, row.WebOutput},
	} {
		if fact.present != entryPoint {
			return fact.name
		}
		if fact.lines != nil {
			for _, line := range *fact.lines {
				if strings.ContainsAny(line, "\t\r\n") {
					return fact.name
				}
			}
		}
	}
	for _, field := range []struct{ name, value string }{
		{"outcome", row.Outcome}, {"schedule", row.Schedule}, {"timezone", row.Timezone},
		{"inputs", row.Inputs}, {"retry", row.Retry}, {"side_effects", row.SideEffects},
		{"owner", row.Owner}, {"disposition", row.Disposition},
	} {
		if blank(field.value) {
			return field.name
		}
	}
	if strings.HasPrefix(strings.TrimSpace(row.Owner), "none") {
		return "owner"
	}
	if !dispositions[row.Disposition] {
		return "disposition"
	}
	if len(row.LegacySrc) == 0 {
		return "legacy_source"
	}
	for _, source := range row.LegacySrc {
		if blank(source) {
			return "legacy_source"
		}
	}
	if blank(row.Notes) {
		return "notes"
	}
	return ""
}

func blank(value string) bool {
	return strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\t\r\n")
}
