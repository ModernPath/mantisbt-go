package reporting

import (
	"slices"
	"testing"
)

// SR-128-0 and SR-129-0 preserve the browser-captured difference between
// contradictory advanced and simple status selections.
func TestLegacyStatusNormalization(t *testing.T) {
	config := filterFixtureConfig()
	fields := map[string][]string{"status[]": {"90"}, "hide_status": {"80"}}
	advanced, err := config.Overlay(config.Defaults(true), fields, true)
	if err != nil || !slices.Equal(advanced.Numbers["status"], []int64{0}) ||
		!slices.Equal(advanced.Numbers["hide_status"], []int64{-2}) {
		t.Fatalf("advanced contradictory status = %v / %v / %v", advanced.Numbers["status"], advanced.Numbers["hide_status"], err)
	}
	simple, err := config.Overlay(config.Defaults(false), map[string][]string{
		"status[]": {"90"}, "hide_status": {"80"}, "view_type": {"simple"},
	}, false)
	if err != nil || !slices.Equal(simple.Numbers["status"], []int64{90}) ||
		!slices.Equal(simple.Numbers["hide_status"], []int64{-2}) {
		t.Fatalf("simple contradictory status = %v / %v / %v", simple.Numbers["status"], simple.Numbers["hide_status"], err)
	}
	limited, err := config.Overlay(config.Defaults(true), map[string][]string{"hide_status": {"80"}}, true)
	if err != nil || !slices.Equal(limited.Numbers["status"], []int64{10, 20, 30, 40, 50}) ||
		!slices.Equal(limited.Numbers["hide_status"], []int64{-2}) {
		t.Fatalf("advanced ANY selected = %v / %v / %v", limited.Numbers["status"], limited.Numbers["hide_status"], err)
	}
}
