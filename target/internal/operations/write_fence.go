package operations

import "strings"

// WriteFenceEnabled returns true when MANTIS_PILOT_WRITE_FENCE is "1" or "true".
func WriteFenceEnabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	v := strings.TrimSpace(strings.ToLower(getenv("MANTIS_PILOT_WRITE_FENCE")))
	return v == "1" || v == "true"
}
