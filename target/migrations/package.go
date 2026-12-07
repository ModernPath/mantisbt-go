// Package migrations provides the immutable SQL package for the deployment artifact.
package migrations

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

//go:embed *.sql
var schemaSQL embed.FS

const ledgerFilename = "0000_migration_ledger.sql"

var migrationName = regexp.MustCompile(`^([0-9]{4})_[a-z][a-z0-9_]*\.sql$`)

type Step struct {
	Version  int    `json:"version"`
	Name     string `json:"name"`
	Checksum string `json:"checksum"`
	SQL      string `json:"-"`
}

type Package struct {
	LedgerSQL string
	Steps     []Step
}

// Load validates the ordered filenames and digests of the exact SQL embedded
// in the artifact. The ledger bootstrap is not an application version.
func Load() (Package, error) {
	entries, err := schemaSQL.ReadDir(".")
	if err != nil {
		return Package{}, errors.New("unable to read the packaged migrations")
	}
	if len(entries) < 2 || entries[0].Name() != ledgerFilename {
		return Package{}, errors.New("the migration package requires the ledger and at least one migration")
	}
	var result Package
	for version, entry := range entries {
		name := entry.Name()
		content, err := schemaSQL.ReadFile(name)
		if err != nil || strings.TrimSpace(string(content)) == "" {
			return Package{}, fmt.Errorf("migration %q has no readable SQL", name)
		}
		if version == 0 {
			result.LedgerSQL = string(content)
			continue
		}
		match := migrationName.FindStringSubmatch(name)
		if match == nil {
			return Package{}, fmt.Errorf("invalid migration filename %q", name)
		}
		number, err := strconv.Atoi(match[1])
		if err != nil || number != version {
			return Package{}, fmt.Errorf("expected migration version %d before %q", version, name)
		}
		digest := sha256.Sum256(content)
		result.Steps = append(result.Steps, Step{Version: version, Name: name,
			Checksum: hex.EncodeToString(digest[:]), SQL: string(content)})
	}
	return result, nil
}
