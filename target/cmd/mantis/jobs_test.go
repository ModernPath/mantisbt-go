package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/jobs/inventory"
)

// TestCase 11df0500-0e22-421a-81d8-c89e53ca27b4
// UR-318 c:ad6b3cd9 the artifact prints the packaged inventory without a
// database or account file, exits 0 and prints the same bytes on every run.
func TestJobsInventoryPrintsPackagedRows(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "mantis")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	golden, err := os.ReadFile("testdata/jobs-inventory.golden")
	if err != nil {
		t.Fatal(err)
	}
	var first []byte
	for run := 0; run < 2; run++ {
		command := exec.CommandContext(t.Context(), binary, "jobs", "inventory")
		// No database URL, no account file and an empty working directory.
		command.Env = []string{}
		command.Dir = dir
		var stdout, stderr bytes.Buffer
		command.Stdout, command.Stderr = &stdout, &stderr
		err := command.Run()
		code := 0
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		// UR-318 c:ad6b3cd9 exits 0.
		if code != 0 {
			t.Fatalf("run %d: exit %d, stderr %q", run, code, stderr.String())
		}
		if run == 0 {
			first = stdout.Bytes()
			continue
		}
		// UR-318 c:ad6b3cd9 the same bytes on every run.
		if !bytes.Equal(stdout.Bytes(), first) {
			t.Fatalf("run %d printed different bytes", run)
		}
	}
	// UR-318 c:ad6b3cd9 the six rows with every field (golden).
	if !bytes.Equal(first, golden) {
		t.Fatalf("output differs from testdata/jobs-inventory.golden:\n%s", first)
	}
	lines := strings.Split(strings.TrimSuffix(string(first), "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("no header: %q", first)
	}
	header := strings.Split(lines[1], "\t")
	var entries []string
	for _, line := range lines[2:] {
		cells := strings.Split(line, "\t")
		// UR-318 c:ad6b3cd9 each row has every column and no blank field.
		if len(cells) != len(header) {
			t.Fatalf("row %q has %d columns, want %d", line, len(cells), len(header))
		}
		for i, cell := range cells {
			if strings.TrimSpace(cell) == "" {
				t.Errorf("row %s: blank %s", cells[0], header[i])
			}
		}
		// UR-318 c:ad6b3cd9 disposition replace, export or retire, and an owner.
		if d := cells[slices.Index(header, "DISPOSITION")]; d != "replace" && d != "export" && d != "retire" {
			t.Errorf("row %s: disposition %q", cells[0], d)
		}
		if o := cells[slices.Index(header, "OWNER")]; strings.HasPrefix(o, "none") {
			t.Errorf("row %s: owner %q", cells[0], o)
		}
		entries = append(entries, cells[0])
	}
	// UR-318 c:ad6b3cd9 one row per legacy entry point and stock plugin.
	want := []string{"scripts/cronjob.php", "scripts/send_emails.php", "plugins/MantisCoreFormatting",
		"plugins/MantisGraph", "plugins/Gravatar", "plugins/XmlImportExport"}
	if !slices.Equal(entries, want) {
		t.Fatalf("entries %q, want %q", entries, want)
	}
}

func intp(v int) *int              { return &v }
func linesp(v ...string) *[]string { l := append([]string{}, v...); return &l }

func validEntryPoint() inventory.Row {
	return inventory.Row{Entry: "scripts/cronjob.php", Kind: "entry_point", LegacyState: "cli_entry",
		IdleExit: intp(0), IdleOutput: linesp(), WebExit: intp(1), WebOutput: linesp("refused"),
		Outcome: "o", Schedule: "none (s)", Timezone: "none (t)", Inputs: "none (i)", Retry: "none (r)",
		SideEffects: "none (e)", Owner: "Operations", Disposition: "replace",
		LegacySrc: []string{"scripts/cronjob.php"}, Notes: "n"}
}

func validPlugin() inventory.Row {
	return inventory.Row{Entry: "plugins/Gravatar", Kind: "plugin", LegacyState: "not_installed",
		Outcome: "o", Schedule: "s", Timezone: "t", Inputs: "i", Retry: "r", SideEffects: "e",
		Owner: "Operations", Disposition: "retire", LegacySrc: []string{"plugins/Gravatar/Gravatar.php"}, Notes: "n"}
}

func runJobsWith(inv inventory.Inventory) (int, string) {
	var out bytes.Buffer
	code := runJobs([]string{"jobs", "inventory"}, &out, func() (inventory.Inventory, error) { return inv, nil })
	return code, out.String()
}

// TestCase 6229eecb-0d2a-4584-86b0-b86ba7a82c66
// SR-384 c:f0064c71 a row with a blank field, a disposition other than
// replace, export or retire, or no owner makes `mantis jobs inventory` exit 1,
// print the row's entry and the failing field, and print no inventory row.
func TestJobsInventoryRefusesIncompleteRow(t *testing.T) {
	fixture := func(mutate func(*inventory.Row, *inventory.Row)) inventory.Inventory {
		entry, plugin := validEntryPoint(), validPlugin()
		if mutate != nil {
			mutate(&entry, &plugin)
		}
		return inventory.Inventory{LegacyRevision: "3c2f93d", Rows: []inventory.Row{entry, plugin}}
	}
	// The unmutated fixture is accepted, so each refusal below is the mutation's.
	if code, out := runJobsWith(fixture(nil)); code != 0 || !strings.Contains(out, "scripts/cronjob.php\t") {
		t.Errorf("valid fixture: exit %d, output %q", code, out)
	}
	cases := []struct {
		name, entry, field string
		mutate             func(e, p *inventory.Row)
	}{
		{"blank outcome", "scripts/cronjob.php", "outcome", func(e, _ *inventory.Row) { e.Outcome = " " }},
		{"blank schedule", "plugins/Gravatar", "schedule", func(_, p *inventory.Row) { p.Schedule = "" }},
		{"blank timezone", "scripts/cronjob.php", "timezone", func(e, _ *inventory.Row) { e.Timezone = "" }},
		{"blank inputs", "scripts/cronjob.php", "inputs", func(e, _ *inventory.Row) { e.Inputs = "" }},
		{"blank retry", "plugins/Gravatar", "retry", func(_, p *inventory.Row) { p.Retry = "" }},
		{"blank side effects", "plugins/Gravatar", "side_effects", func(_, p *inventory.Row) { p.SideEffects = "" }},
		{"blank notes", "plugins/Gravatar", "notes", func(_, p *inventory.Row) { p.Notes = "" }},
		{"no legacy source", "plugins/Gravatar", "legacy_source", func(_, p *inventory.Row) { p.LegacySrc = nil }},
		{"blank legacy source", "plugins/Gravatar", "legacy_source", func(_, p *inventory.Row) { p.LegacySrc = []string{""} }},
		{"no owner", "scripts/cronjob.php", "owner", func(e, _ *inventory.Row) { e.Owner = "" }},
		{"owner in none form", "plugins/Gravatar", "owner", func(_, p *inventory.Row) { p.Owner = "none (nobody)" }},
		{"disposition keep", "scripts/cronjob.php", "disposition", func(e, _ *inventory.Row) { e.Disposition = "keep" }},
		{"disposition blank", "plugins/Gravatar", "disposition", func(_, p *inventory.Row) { p.Disposition = "" }},
		{"disposition in none form", "plugins/Gravatar", "disposition", func(_, p *inventory.Row) { p.Disposition = "none (undecided)" }},
		{"unknown kind", "plugins/Gravatar", "kind", func(_, p *inventory.Row) { p.Kind = "timer" }},
		{"unknown legacy state", "plugins/Gravatar", "legacy_state", func(_, p *inventory.Row) { p.LegacyState = "installed" }},
		{"entry point not cli_entry", "scripts/cronjob.php", "legacy_state", func(e, _ *inventory.Row) { e.LegacyState = "enabled" }},
		{"plugin with cli_entry", "plugins/Gravatar", "legacy_state", func(_, p *inventory.Row) { p.LegacyState = "cli_entry" }},
		{"missing idle exit", "scripts/cronjob.php", "idle_exit", func(e, _ *inventory.Row) { e.IdleExit = nil }},
		{"missing idle output", "scripts/cronjob.php", "idle_output", func(e, _ *inventory.Row) { e.IdleOutput = nil }},
		{"missing web exit", "scripts/cronjob.php", "web_exit", func(e, _ *inventory.Row) { e.WebExit = nil }},
		{"missing web output", "scripts/cronjob.php", "web_output", func(e, _ *inventory.Row) { e.WebOutput = nil }},
		{"entry-point fact on a plugin", "plugins/Gravatar", "idle_exit", func(_, p *inventory.Row) { p.IdleExit = intp(0) }},
		{"tab in a field", "plugins/Gravatar", "notes", func(_, p *inventory.Row) { p.Notes = "a\tb" }},
		{"duplicate entry", "scripts/cronjob.php", "entry", func(e, p *inventory.Row) { *p = *e }},
		{"plugin entry without basename", "plugins/", "entry", func(_, p *inventory.Row) { p.Entry = "plugins/" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out := runJobsWith(fixture(c.mutate))
			// SR-384 c:f0064c71 exit 1 with the row's entry and the failing field, no row printed.
			if code != 1 {
				t.Errorf("exit %d, want 1", code)
			}
			if want := "inventory row " + c.entry + ": " + c.field + "\n"; out != want {
				t.Errorf("output %q, want %q", out, want)
			}
		})
	}

	// SR-384 c:f0064c71 a missing output list differs from an empty one in the packaged JSON.
	base := `{"legacy_revision":"3c2f93d","rows":[{"entry":"scripts/cronjob.php","kind":"entry_point","legacy_state":"cli_entry",` +
		`"idle_exit":0,%s"web_exit":1,"web_output":["refused"],"outcome":"o","schedule":"s","timezone":"t","inputs":"i",` +
		`"retry":"r","side_effects":"e","owner":"Operations","disposition":"replace","legacy_source":["scripts/cronjob.php"],"notes":"n"}]}`
	for _, c := range []struct {
		idleOutput string
		code       int
		out        string
	}{{`"idle_output":[],`, 0, "scripts/cronjob.php\tentry_point\tcli_entry\t0\t(empty)\t"}, {``, 1, "inventory row scripts/cronjob.php: idle_output\n"}} {
		inv, err := inventory.Parse([]byte(strings.Replace(base, "%s", c.idleOutput, 1)))
		if err != nil {
			t.Fatal(err)
		}
		code, out := runJobsWith(inv)
		if code != c.code || !strings.Contains(out, c.out) || (c.code == 1 && out != c.out) {
			t.Errorf("idle_output %q: exit %d, output %q", c.idleOutput, code, out)
		}
	}
}

func TestJobsUnknownSubcommandPrintsUsage(t *testing.T) {
	for _, args := range [][]string{{"jobs"}, {"jobs", "run"}, {"jobs", "inventory", "extra"}} {
		var out bytes.Buffer
		code := runJobs(args, &out, inventory.Load)
		if code != 2 || out.String() != jobsUsage+"\n" {
			t.Errorf("%q: exit %d, output %q", args, code, out.String())
		}
	}
}
