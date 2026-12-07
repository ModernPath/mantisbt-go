package main

import (
	"io"

	"mantisbtmodern.local/pilot/internal/jobs/inventory"
)

const jobsUsage = "usage: mantis jobs inventory"

// runJobs runs `mantis jobs inventory` and returns the exit status.
func runJobs(args []string, out io.Writer, load func() (inventory.Inventory, error)) int {
	return 0
}
