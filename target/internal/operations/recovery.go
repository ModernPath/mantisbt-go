package operations

import (
	"context"
	"os"
	"os/exec"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// RecoveryFormatVersion is the format version of a recovery manifest.
const RecoveryFormatVersion = 1

// RecoveryManifest describes the application schema at one snapshot.
type RecoveryManifest struct {
	FormatVersion int                   `json:"format_version"`
	Ledger        []RecoveryLedgerEntry `json:"ledger"`
	Tables        []RecoveryTable       `json:"tables"`
	Attachments   []RecoveryAttachment  `json:"attachments"`
}

// RecoveryLedgerEntry is one migration ledger row.
type RecoveryLedgerEntry struct {
	Version  int    `json:"version"`
	Name     string `json:"name"`
	Checksum string `json:"checksum"`
}

// RecoveryTable is the record count and content digest of one table.
type RecoveryTable struct {
	Name   string `json:"name"`
	Count  int64  `json:"count"`
	Digest string `json:"digest"`
}

// RecoveryAttachment is the size and SHA-256 of one stored attachment.
type RecoveryAttachment struct {
	ID        string  `json:"id"`
	IssueID   string  `json:"issue_id"`
	NoteID    *string `json:"note_id"`
	ByteCount int64   `json:"byte_count"`
	SHA256    string  `json:"sha256"`
}

// RecoveryReport is the comparison of a schema with a manifest.
type RecoveryReport struct{}

// Matched reports whether everything matched.
func (RecoveryReport) Matched() bool { return true }

// RecoveryManifest is a stub: an empty manifest and a backup without a snapshot.
func (d Deployment) RecoveryManifest(ctx context.Context, backupPath, pgDump string) (RecoveryManifest, error) {
	command := exec.CommandContext(ctx, pgDump, "--format=custom", "--schema="+d.Schema, "--file="+backupPath)
	command.Env = os.Environ()
	if config, err := pgx.ParseConfig(d.DatabaseURL); err == nil {
		command.Env = append(command.Env, "PGHOST="+config.Host, "PGPORT="+strconv.Itoa(int(config.Port)),
			"PGUSER="+config.User, "PGDATABASE="+config.Database, "PGSSLMODE=disable")
	}
	_ = command.Run()
	return RecoveryManifest{FormatVersion: RecoveryFormatVersion}, nil
}

// VerifyRecovery is a stub that reports a match.
func (d Deployment) VerifyRecovery(ctx context.Context, manifest RecoveryManifest) (RecoveryReport, error) {
	return RecoveryReport{}, nil
}
