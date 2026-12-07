package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"mantisbtmodern.local/pilot/internal/operations"
)

const recoveryUsage = "usage: mantis recovery manifest --out <file> --backup <file> | mantis recovery verify --manifest <file>"

// runRecovery runs `mantis recovery manifest|verify` as the migration role with
// MANTIS_MIGRATION_DATABASE_URL, MANTIS_APPLICATION_SCHEMA and MANTIS_PG_DUMP.
// It exits 0 on success, 1 on a failed check or a difference and 2 on usage
// or an unreadable manifest. Output carries names, counts, IDs and digests
// only, never content or connection settings.
func runRecovery(args []string, getenv func(string) string, out io.Writer) int {
	flags, ok := recoveryFlags(args)
	if !ok {
		fmt.Fprintln(out, recoveryUsage)
		return 2
	}
	d := operations.Deployment{DatabaseURL: getenv("MANTIS_MIGRATION_DATABASE_URL"), Schema: getenv("MANTIS_APPLICATION_SCHEMA")}
	ctx := context.Background()
	if args[1] == "manifest" {
		pgDump := getenv("MANTIS_PG_DUMP")
		if pgDump == "" {
			pgDump = "pg_dump"
		}
		return recoveryManifest(ctx, d, flags["--out"], flags["--backup"], pgDump, out)
	}
	return recoveryVerify(ctx, d, flags["--manifest"], out)
}

// recoveryFlags accepts exactly `manifest --out <file> --backup <file>` (in
// either order) or `verify --manifest <file>`. SR-383 c:a6abab81
func recoveryFlags(args []string) (map[string]string, bool) {
	if len(args) < 2 || args[0] != "recovery" {
		return nil, false
	}
	var allowed []string
	switch args[1] {
	case "manifest":
		allowed = []string{"--out", "--backup"}
	case "verify":
		allowed = []string{"--manifest"}
	default:
		return nil, false
	}
	rest := args[2:]
	if len(rest) != 2*len(allowed) {
		return nil, false
	}
	flags := map[string]string{}
	for i := 0; i < len(rest); i += 2 {
		name, value := rest[i], rest[i+1]
		known := false
		for _, flag := range allowed {
			known = known || flag == name
		}
		if _, repeated := flags[name]; !known || repeated || value == "" {
			return nil, false
		}
		flags[name] = value
	}
	if args[1] == "manifest" && filepath.Clean(flags["--out"]) == filepath.Clean(flags["--backup"]) {
		return nil, false
	}
	return flags, true
}

func printRecoveryFailure(out io.Writer, err error) {
	var failure *operations.RecoveryFailure
	if !errors.As(err, &failure) {
		failure = &operations.RecoveryFailure{Family: operations.FamilyBackup, Check: operations.CheckBackup, Detail: "unable to write the manifest and backup"}
	}
	fmt.Fprintf(out, "FAIL\t%s\t%s\t%s\t%s\n", failure.Family, failure.Check, failure.Category, failure.Detail)
}

// recoveryManifest writes the manifest and the backup to temporary files in
// their directories and renames both only after both succeed.
// SR-382 c:04c4d0cc c:9502a2e9 c:4d6e408d
func recoveryManifest(ctx context.Context, d operations.Deployment, outPath, backupPath, pgDump string, out io.Writer) int {
	var temporary []string
	defer func() {
		for _, path := range temporary {
			_ = os.Remove(path)
		}
	}()
	create := func(path string) (*os.File, error) {
		file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
		if err == nil {
			temporary = append(temporary, file.Name())
		}
		return file, err
	}
	manifestFile, err := create(outPath)
	if err != nil {
		printRecoveryFailure(out, nil)
		return 1
	}
	defer manifestFile.Close()
	backupFile, err := create(backupPath)
	if err != nil {
		printRecoveryFailure(out, nil)
		return 1
	}
	backupFile.Close()

	manifest, err := d.RecoveryManifest(ctx, backupFile.Name(), pgDump)
	if err != nil {
		printRecoveryFailure(out, err)
		return 1
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		printRecoveryFailure(out, nil)
		return 1
	}
	encoded = append(encoded, '\n')
	if _, err := manifestFile.Write(encoded); err != nil || manifestFile.Sync() != nil || manifestFile.Close() != nil {
		printRecoveryFailure(out, nil)
		return 1
	}
	if err := os.Rename(backupFile.Name(), backupPath); err != nil {
		printRecoveryFailure(out, nil)
		return 1
	}
	if err := os.Rename(manifestFile.Name(), outPath); err != nil {
		_ = os.Remove(backupPath)
		printRecoveryFailure(out, nil)
		return 1
	}
	temporary = nil
	fmt.Fprintf(out, "MANIFEST\twritten\t%d tables\t%d attachments\n", len(manifest.Tables), len(manifest.Attachments))
	return 0
}

// readRecoveryManifest refuses an unreadable or malformed manifest before any
// connection. SR-383 c:a6abab81
func readRecoveryManifest(path string) (operations.RecoveryManifest, error) {
	var manifest operations.RecoveryManifest
	raw, err := os.ReadFile(path)
	if err != nil {
		return manifest, fmt.Errorf("recovery manifest %s cannot be read", path)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		var syntax *json.SyntaxError
		var typed *json.UnmarshalTypeError
		switch {
		case errors.As(err, &syntax), errors.As(err, &typed), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			return manifest, fmt.Errorf("recovery manifest %s is not valid JSON", path)
		default:
			return manifest, fmt.Errorf("recovery manifest %s has an unknown field", path)
		}
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return manifest, fmt.Errorf("recovery manifest %s is not valid JSON", path)
	}
	if manifest.FormatVersion != operations.RecoveryFormatVersion {
		return manifest, fmt.Errorf("recovery manifest %s has an unknown format version", path)
	}
	return manifest, nil
}

// recoveryVerify compares the database with the manifest and prints each
// table and attachment outcome. SR-383 c:3158e32b c:d1471f21 c:bf37c4cf c:62b5d287
func recoveryVerify(ctx context.Context, d operations.Deployment, path string, out io.Writer) int {
	manifest, err := readRecoveryManifest(path)
	if err != nil {
		fmt.Fprintln(out, err)
		return 2
	}
	report, err := d.VerifyRecovery(ctx, manifest)
	if err != nil {
		printRecoveryFailure(out, err)
		return 1
	}
	if difference := report.Ledger; difference != nil {
		// SR-383 c:bf37c4cf no table is compared after a ledger difference.
		fmt.Fprintf(out, "LEDGER\tdiffers\tmanifest version %d\tdatabase version %d\tfirst differing version %d\n",
			difference.ManifestVersion, difference.DatabaseVersion, difference.FirstDiffering)
		fmt.Fprintln(out, "VERDICT\tdiffers")
		return 1
	}
	count := func(value *int64) string {
		if value == nil {
			return "-"
		}
		return fmt.Sprint(*value)
	}
	for _, table := range report.Tables {
		switch table.Status {
		case operations.TableMatched:
			fmt.Fprintf(out, "TABLE\t%s\tmatched\t%d\n", table.Name, *table.ManifestCount)
		case operations.TableDiffers:
			digest := "digest matches"
			if table.DigestDiffers {
				digest = "digest differs"
			}
			fmt.Fprintf(out, "TABLE\t%s\tdiffers\tmanifest %s\tdatabase %s\t%s\n", table.Name, count(table.ManifestCount), count(table.DatabaseCount), digest)
		default:
			fmt.Fprintf(out, "TABLE\t%s\t%s\tmanifest %s\tdatabase %s\n", table.Name, table.Status, count(table.ManifestCount), count(table.DatabaseCount))
		}
	}
	if report.AttachmentsMatched() {
		fmt.Fprintf(out, "ATTACHMENTS\tmatched\t%d\n", report.ManifestAttachments)
	} else {
		fmt.Fprintf(out, "ATTACHMENTS\tdiffers\tmanifest %d\tdatabase %d\n", report.ManifestAttachments, report.DatabaseAttachments)
		for _, id := range report.MissingAttachments {
			fmt.Fprintf(out, "ATTACHMENT\t%s\t%s\n", id, operations.TableMissing)
		}
		for _, id := range report.ExtraAttachments {
			fmt.Fprintf(out, "ATTACHMENT\t%s\t%s\n", id, operations.TableNotInManifest)
		}
		for _, changed := range report.ChangedAttachments {
			what := "sha256"
			switch {
			case changed.ByteCount && changed.SHA256Differs:
				what = "byte count, sha256"
			case changed.ByteCount:
				what = "byte count"
			}
			fmt.Fprintf(out, "ATTACHMENT\t%s\tdiffers\t%s\n", changed.ID, what)
		}
	}
	if !report.Matched() {
		fmt.Fprintln(out, "VERDICT\tdiffers")
		return 1
	}
	fmt.Fprintln(out, "VERDICT\tmatched")
	return 0
}
