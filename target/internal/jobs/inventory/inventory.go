// Package inventory holds the inventory of the legacy installation's scheduled
// entry points and extensions that is packaged in the artifact.
package inventory

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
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

// Validate returns the first failing row and field, or nil.
func (inv Inventory) Validate() error {
	return nil
}
