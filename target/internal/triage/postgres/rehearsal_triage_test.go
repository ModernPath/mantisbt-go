package postgres

import (
	"slices"
	"testing"

	"mantisbtmodern.local/pilot/internal/triage"
)

func TestTriageCandidateRankingIsBoundedAndDeterministic(t *testing.T) {
	source := triage.Evidence{Summary: "OVERHEAT motor", Description: "Diagnosed rotor vibration"}
	evidence := func(id, summary string) triage.Evidence {
		return triage.Evidence{Ref: triage.IssueRef{ID: id}, Summary: summary}
	}
	latest := []triage.Evidence{
		evidence("outside", "login password problem"),
		evidence("latest", "rotor rotor ROTOR"),
		evidence("maximum-first", "Rotor vibration and overheat"),
		evidence("maximum-second", "OVERHEAT vibration rotor"),
		evidence("moderate", "Motor overheat"),
		evidence("latest-tiebreak", "Rotor issue"),
		evidence("too-late", "Rotor error"),
	}
	got := rankTriageCandidates(source, latest)
	want := []string{"maximum-first", "maximum-second", "moderate", "latest", "latest-tiebreak"}
	if !slices.Equal(got, want) {
		t.Fatalf("candidate order = %v, want %v", got, want)
	}
	if got := rankTriageCandidates(source, latest[:1]); len(got) != 0 {
		t.Fatalf("unrelated issue entered the triage candidate pool: %v", got)
	}
}
