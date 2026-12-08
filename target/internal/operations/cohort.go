package operations

import (
	"errors"
	"strings"
)

type CohortMode string

const (
	CohortDisabled CohortMode = "disabled"
	CohortPilot    CohortMode = "pilot"
	CohortExpanded CohortMode = "expanded"
)

var ErrInvalidCohortMode = errors.New("invalid MANTIS_PILOT_COHORT_MODE")

type CohortConfig struct {
	Mode   CohortMode
	Actors map[string]bool
}

// ParseCohortConfig parses MANTIS_PILOT_COHORT_MODE (disabled|pilot|expanded)
// and MANTIS_PILOT_COHORT_ACTORS (comma-separated trimmed actor IDs).
func ParseCohortConfig(getenv func(string) string) (CohortConfig, error) {
	if getenv == nil {
		return CohortConfig{Mode: CohortDisabled}, nil
	}
	rawMode := strings.TrimSpace(getenv("MANTIS_PILOT_COHORT_MODE"))
	var mode CohortMode
	switch rawMode {
	case "", string(CohortDisabled):
		mode = CohortDisabled
	case string(CohortPilot):
		mode = CohortPilot
	case string(CohortExpanded):
		mode = CohortExpanded
	default:
		return CohortConfig{}, ErrInvalidCohortMode
	}
	actors := make(map[string]bool)
	for _, part := range strings.Split(getenv("MANTIS_PILOT_COHORT_ACTORS"), ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			actors[trimmed] = true
		}
	}
	return CohortConfig{Mode: mode, Actors: actors}, nil
}

// Allows returns true when actorID is permitted to perform mutations under c.
func (c CohortConfig) Allows(actorID string) bool {
	switch c.Mode {
	case "", CohortDisabled, CohortExpanded:
		return true
	case CohortPilot:
		return actorID != "" && c.Actors[actorID]
	default:
		return false
	}
}
