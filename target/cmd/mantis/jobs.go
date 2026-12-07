package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"mantisbtmodern.local/pilot/internal/jobs/inventory"
)

const jobsUsage = "usage: mantis jobs inventory"

// jobsInventoryColumns are the printed columns, in the order of the row fields.
var jobsInventoryColumns = []string{"ENTRY", "KIND", "LEGACY_STATE", "IDLE_EXIT", "IDLE_OUTPUT", "WEB_EXIT", "WEB_OUTPUT",
	"OUTCOME", "SCHEDULE", "TIMEZONE", "INPUTS", "RETRY", "SIDE_EFFECTS", "OWNER", "DISPOSITION", "LEGACY_SOURCE", "NOTES"}

// runJobs runs `mantis jobs inventory` and returns the exit status. It reads
// only the inventory that load returns; it needs no database or account file.
func runJobs(args []string, out io.Writer, load func() (inventory.Inventory, error)) int {
	if len(args) != 2 || args[0] != "jobs" || args[1] != "inventory" {
		fmt.Fprintln(out, jobsUsage)
		return 2
	}
	inv, err := load()
	if err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	// SR-384 c:f0064c71 an invalid row exits 1 with its entry and field, before any row is printed.
	if err := inv.Validate(); err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	// UR-318 c:ad6b3cd9 one tab-separated row per entry, in the packaged order.
	var b strings.Builder
	fmt.Fprintf(&b, "LEGACY_REVISION\t%s\n", inv.LegacyRevision)
	b.WriteString(strings.Join(jobsInventoryColumns, "\t") + "\n")
	for _, row := range inv.Rows {
		cells := []string{row.Entry, row.Kind, row.LegacyState,
			exitCell(row.IdleExit), linesCell(row.IdleOutput), exitCell(row.WebExit), linesCell(row.WebOutput),
			row.Outcome, row.Schedule, row.Timezone, row.Inputs, row.Retry, row.SideEffects,
			row.Owner, row.Disposition, strings.Join(row.LegacySrc, " / "), row.Notes}
		b.WriteString(strings.Join(cells, "\t") + "\n")
	}
	io.WriteString(out, b.String())
	return 0
}

// exitCell prints an entry-point exit status, or `-` on a plugin row.
func exitCell(exit *int) string {
	if exit == nil {
		return "-"
	}
	return strconv.Itoa(*exit)
}

// linesCell prints output lines joined by ` / `, `(empty)` for none, or `-` on a plugin row.
func linesCell(lines *[]string) string {
	switch {
	case lines == nil:
		return "-"
	case len(*lines) == 0:
		return "(empty)"
	}
	return strings.Join(*lines, " / ")
}
