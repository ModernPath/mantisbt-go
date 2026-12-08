package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/jobs/inventory"
)

// The legacy captures are byte-identical copies of run-a.json of
// mantisbt_modern/docs/showcase/legacy-integration-operations-capture/scheduler
// and .../plugin-inventory, taken at legacy 3c2f93d64fee9783154415b1aee99f733818601e.
//
// Compared facts (EC-7): the scripts/cronjob.php row's CLI run with nothing to
// do and its run outside the CLI, and the legacy states of the plugin rows.
// Normalizations: a plugin row is matched by the basename of its entry
// (`plugins/<basename>`); the output lines of a run are compared as lines, and
// stock_cron.output_bytes with the byte length of those lines each ended by a
// newline; plugin priority, protection and schema checkpoint are not compared.
// No capture covers scripts/send_emails.php, so its facts are not compared.
const (
	legacySchedulerCapture       = "testdata/legacy_scheduler_run_a.json"
	legacySchedulerSHA256        = "bd69dbb9933cb285c25c9c019793d2f7188261df36fa84b2b7c8fa0ce3c601d4"
	legacyPluginInventoryCapture = "testdata/legacy_plugin_inventory_run_a.json"
	legacyPluginInventorySHA256  = "2282d1146833d2b51ed15126ef064478070b9d18d4732ab7a51473d7bcaccf31"
)

type legacyRun struct {
	Exit   int      `json:"exit"`
	Output []string `json:"output"`
}

type legacyScheduler struct {
	Revision                   string    `json:"legacy_revision"`
	WithoutRegisteredCallbacks legacyRun `json:"without_registered_callbacks"`
	NonCLIWithCallbacks        legacyRun `json:"non_cli_with_callbacks"`
}

type legacyPluginInventory struct {
	Reference              string           `json:"reference"`
	InitialRegistrations   map[string][]any `json:"initial_registrations"`
	OfferedInstallControls []string         `json:"offered_install_controls"`
	StockCron              struct {
		CLIExit     int `json:"cli_exit"`
		OutputBytes int `json:"output_bytes"`
	} `json:"stock_cron"`
}

// readCapture checks the digest of a capture copy and then parses it.
func readCapture(t *testing.T, path, digest string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != digest {
		t.Fatalf("%s: SHA-256 %s, want %s", path, got, digest)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatal(err)
	}
}

func readLegacyInventoryCaptures(t *testing.T) (legacyScheduler, legacyPluginInventory) {
	t.Helper()
	var scheduler legacyScheduler
	var plugins legacyPluginInventory
	readCapture(t, legacySchedulerCapture, legacySchedulerSHA256, &scheduler)
	readCapture(t, legacyPluginInventoryCapture, legacyPluginInventorySHA256, &plugins)
	return scheduler, plugins
}

func pluginBasenames(inv inventory.Inventory, state string) []string {
	var names []string
	for _, row := range inv.Rows {
		if row.Kind == inventory.KindPlugin && row.LegacyState == state {
			names = append(names, strings.TrimPrefix(row.Entry, "plugins/"))
		}
	}
	slices.Sort(names)
	return names
}

func outputBytes(lines []string) int {
	n := 0
	for _, line := range lines {
		n += len(line) + 1
	}
	return n
}

// compareLegacyInventory returns the capture fields whose values differ from
// the packaged inventory, in a fixed order; nil when all agree.
// SR-384 c:14881cc5 the legacy states and cron entry-point facts agree with the captures.
func compareLegacyInventory(inv inventory.Inventory, scheduler legacyScheduler, plugins legacyPluginInventory) []string {
	var failed []string
	check := func(field string, ok bool) {
		if !ok {
			failed = append(failed, field)
		}
	}
	cron, _ := inv.Row("scripts/cronjob.php")
	exitIs := func(p *int, want int) bool { return p != nil && *p == want }
	linesAre := func(p *[]string, want []string) bool { return p != nil && slices.Equal(*p, want) }
	check("without_registered_callbacks.exit", exitIs(cron.IdleExit, scheduler.WithoutRegisteredCallbacks.Exit))
	check("without_registered_callbacks.output", linesAre(cron.IdleOutput, scheduler.WithoutRegisteredCallbacks.Output))
	check("stock_cron.cli_exit", exitIs(cron.IdleExit, plugins.StockCron.CLIExit))
	check("stock_cron.output_bytes", cron.IdleOutput != nil && outputBytes(*cron.IdleOutput) == plugins.StockCron.OutputBytes)
	check("non_cli_with_callbacks.exit", exitIs(cron.WebExit, scheduler.NonCLIWithCallbacks.Exit))
	check("non_cli_with_callbacks.output", linesAre(cron.WebOutput, scheduler.NonCLIWithCallbacks.Output))

	var enabled []string
	for name, registration := range plugins.InitialRegistrations {
		if len(registration) > 0 && registration[0] == true {
			enabled = append(enabled, name)
		}
	}
	slices.Sort(enabled)
	check("initial_registrations", len(enabled) > 0 && slices.Equal(pluginBasenames(inv, inventory.StateEnabled), enabled))
	offered := slices.Sorted(slices.Values(plugins.OfferedInstallControls))
	check("offered_install_controls", len(offered) > 0 && slices.Equal(pluginBasenames(inv, inventory.StateNotInstalled), offered))
	return failed
}

func packagedInventory(t *testing.T) inventory.Inventory {
	t.Helper()
	inv, err := inventory.Load()
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// TestCase 06191987-5ef7-4ab5-a6bb-30617e140d0b
// SR-384 c:14881cc5 the packaged inventory's legacy states and cron
// entry-point facts equal the legacy scheduler and plugin-inventory captures.
func TestJobsInventoryReplayMatchesLegacyCaptures(t *testing.T) {
	scheduler, plugins := readLegacyInventoryCaptures(t)
	inv := packagedInventory(t)
	if inv.LegacyRevision != scheduler.Revision || inv.LegacyRevision != plugins.Reference {
		t.Fatalf("inventory revision %q, captures %q and %q", inv.LegacyRevision, scheduler.Revision, plugins.Reference)
	}
	// The command prints this inventory only when it validates.
	if err := inv.Validate(); err != nil {
		t.Fatalf("packaged inventory: %v", err)
	}
	// SR-384 c:14881cc5 every compared field agrees.
	if failed := compareLegacyInventory(inv, scheduler, plugins); failed != nil {
		t.Fatalf("packaged inventory differs from the legacy captures in %q", failed)
	}
}

// TestCase f0eac259-533f-4008-b878-e56fc97a4a2a
// SR-384 c:dabacb51 changing one compared capture value, in the parsed copy
// after its digest check, fails the comparison on exactly that field.
func TestJobsInventoryBreakFailsOnChangedField(t *testing.T) {
	inv := packagedInventory(t)
	cases := []struct {
		name, field string
		mutate      func(*legacyScheduler, *legacyPluginInventory)
	}{
		{"idle exit", "without_registered_callbacks.exit", func(s *legacyScheduler, _ *legacyPluginInventory) {
			s.WithoutRegisteredCallbacks.Exit = 1
		}},
		{"idle output line added", "without_registered_callbacks.output", func(s *legacyScheduler, _ *legacyPluginInventory) {
			s.WithoutRegisteredCallbacks.Output = append(s.WithoutRegisteredCallbacks.Output, "EVENT_CRONJOB: fixture-first")
		}},
		{"web exit", "non_cli_with_callbacks.exit", func(s *legacyScheduler, _ *legacyPluginInventory) {
			s.NonCLIWithCallbacks.Exit = 0
		}},
		{"web output line changed", "non_cli_with_callbacks.output", func(s *legacyScheduler, _ *legacyPluginInventory) {
			s.NonCLIWithCallbacks.Output[0] += "!"
		}},
		{"web output line removed", "non_cli_with_callbacks.output", func(s *legacyScheduler, _ *legacyPluginInventory) {
			s.NonCLIWithCallbacks.Output = s.NonCLIWithCallbacks.Output[:0]
		}},
		{"formatting disabled", "initial_registrations", func(_ *legacyScheduler, p *legacyPluginInventory) {
			p.InitialRegistrations["MantisCoreFormatting"][0] = false
		}},
		{"another plugin enabled", "initial_registrations", func(_ *legacyScheduler, p *legacyPluginInventory) {
			p.InitialRegistrations["Gravatar"] = []any{true, float64(3), false}
		}},
		{"enabled plugin renamed", "initial_registrations", func(_ *legacyScheduler, p *legacyPluginInventory) {
			p.InitialRegistrations["MantisCoreFormat"] = p.InitialRegistrations["MantisCoreFormatting"]
			delete(p.InitialRegistrations, "MantisCoreFormatting")
		}},
		{"offered plugin removed", "offered_install_controls", func(_ *legacyScheduler, p *legacyPluginInventory) {
			p.OfferedInstallControls = p.OfferedInstallControls[1:]
		}},
		{"offered plugin added", "offered_install_controls", func(_ *legacyScheduler, p *legacyPluginInventory) {
			p.OfferedInstallControls = append(p.OfferedInstallControls, "Source")
		}},
		{"offered plugin renamed", "offered_install_controls", func(_ *legacyScheduler, p *legacyPluginInventory) {
			p.OfferedInstallControls[0] = "Gravatars"
		}},
		{"stock cron exit", "stock_cron.cli_exit", func(_ *legacyScheduler, p *legacyPluginInventory) {
			p.StockCron.CLIExit = 255
		}},
		{"stock cron output bytes", "stock_cron.output_bytes", func(_ *legacyScheduler, p *legacyPluginInventory) {
			p.StockCron.OutputBytes = 1
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			scheduler, plugins := readLegacyInventoryCaptures(t)
			// SR-384 c:dabacb51 the unmutated comparison passes before each change.
			if failed := compareLegacyInventory(inv, scheduler, plugins); failed != nil {
				t.Fatalf("unmutated comparison failed in %q", failed)
			}
			c.mutate(&scheduler, &plugins)
			// SR-384 c:dabacb51 the comparison fails and names exactly the changed field.
			if failed := compareLegacyInventory(inv, scheduler, plugins); !slices.Equal(failed, []string{c.field}) {
				t.Fatalf("comparison failed in %q, want exactly %q", failed, c.field)
			}
		})
	}
}
