package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrArchiveInvalidDisposition = errors.New("invalid archive disposition")
	ErrArchiveMissingFile        = errors.New("archive file missing")
	ErrArchiveTampered           = errors.New("archive file digest mismatch")
)

type ArchiveDisposition string

const (
	ArchiveKeep    ArchiveDisposition = "archive"
	ArchiveDrop    ArchiveDisposition = "drop"
	ArchiveRetain  ArchiveDisposition = "retain"
)

// ArchiveDispositions maps each retired feature family to its owner disposition.
type ArchiveDispositions struct {
	News         ArchiveDisposition `json:"news"`
	Sponsorships ArchiveDisposition `json:"sponsorships"`
	ProjectFiles ArchiveDisposition `json:"project_files"`
	PluginConfig ArchiveDisposition `json:"plugin_config"`
}

func (d ArchiveDispositions) Validate() error {
	for _, v := range []ArchiveDisposition{d.News, d.Sponsorships, d.ProjectFiles, d.PluginConfig} {
		switch v {
		case ArchiveKeep, ArchiveDrop, ArchiveRetain:
		default:
			return ErrArchiveInvalidDisposition
		}
	}
	return nil
}

type ArchiveFileEntry struct {
	Family      string             `json:"family"`
	File        string             `json:"file"`
	Disposition ArchiveDisposition `json:"disposition"`
	RowCount    int                `json:"row_count"`
	SHA256      string             `json:"sha256"`
}

type ArchiveManifest struct {
	Files []ArchiveFileEntry `json:"files"`
}

// ExportArchive exports retired legacy MantisBT feature tables in a
// RepeatableRead ReadOnly snapshot to canonical JSON files + manifest.json.
func ExportArchive(ctx context.Context, pool *pgxpool.Pool, dispositions ArchiveDispositions, outDir string) (ArchiveManifest, error) {
	if err := dispositions.Validate(); err != nil {
		return ArchiveManifest{}, err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return ArchiveManifest{}, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ArchiveManifest{}, err
	}
	defer tx.Rollback(ctx)

	specs := []struct {
		family string
		file   string
		disp   ArchiveDisposition
		query  string
	}{
		{
			"news", "news.json", dispositions.News,
			`SELECT jsonb_build_object('id', id, 'project_id', project_id, 'poster_id', poster_id, 'headline', headline, 'body', body, 'date_posted', date_posted) FROM mantis_news_table ORDER BY id ASC`,
		},
		{
			"sponsorships", "sponsorships.json", dispositions.Sponsorships,
			`SELECT jsonb_build_object('id', id, 'bug_id', bug_id, 'user_id', user_id, 'amount', amount, 'paid', paid, 'date_submitted', date_submitted) FROM mantis_sponsorship_table ORDER BY id ASC`,
		},
		{
			"project_files", "project_files.json", dispositions.ProjectFiles,
			`SELECT jsonb_build_object('id', id, 'project_id', project_id, 'title', title, 'filename', filename, 'filesize', filesize, 'date_added', date_added) FROM mantis_project_file_table ORDER BY id ASC`,
		},
		{
			"plugin_config", "plugin_config.json", dispositions.PluginConfig,
			`SELECT jsonb_build_object('kind', 'plugin', 'basename', basename, 'enabled', enabled, 'priority', priority, 'protected', protected) FROM mantis_plugin_table ORDER BY basename ASC`,
		},
		{
			"config", "config.json", dispositions.PluginConfig,
			`SELECT jsonb_build_object('config_id', config_id, 'project_id', project_id, 'user_id', user_id, 'type', type, 'value', value) FROM mantis_config_table ORDER BY config_id ASC, project_id ASC, user_id ASC`,
		},
	}

	var manifest ArchiveManifest
	for _, spec := range specs {
		var items []json.RawMessage
		rows, err := tx.Query(ctx, spec.query)
		if err != nil {
			return ArchiveManifest{}, fmt.Errorf("query %s: %w", spec.family, err)
		}
		for rows.Next() {
			var raw json.RawMessage
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				return ArchiveManifest{}, err
			}
			items = append(items, raw)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ArchiveManifest{}, err
		}
		rows.Close()
		if items == nil {
			items = []json.RawMessage{}
		}
		encoded, err := json.MarshalIndent(items, "", "  ")
		if err != nil {
			return ArchiveManifest{}, err
		}
		encoded = append(encoded, '\n')
		if err := os.WriteFile(filepath.Join(outDir, spec.file), encoded, 0o644); err != nil {
			return ArchiveManifest{}, err
		}
		sum := sha256.Sum256(encoded)
		manifest.Files = append(manifest.Files, ArchiveFileEntry{
			Family:      spec.family,
			File:        spec.file,
			Disposition: spec.disp,
			RowCount:    len(items),
			SHA256:      hex.EncodeToString(sum[:]),
		})
	}

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return ArchiveManifest{}, err
	}
	manifestBytes = append(manifestBytes, '\n')
	if err := os.WriteFile(filepath.Join(outDir, "manifest.json"), manifestBytes, 0o644); err != nil {
		return ArchiveManifest{}, err
	}
	return manifest, nil
}

// VerifyArchive checks that every file in manifest.json exists and matches its SHA-256 digest.
func VerifyArchive(dir string) error {
	manifestBytes, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return ErrArchiveMissingFile
	}
	var manifest ArchiveManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return err
	}
	for _, entry := range manifest.Files {
		data, err := os.ReadFile(filepath.Join(dir, entry.File))
		if err != nil {
			return ErrArchiveMissingFile
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != entry.SHA256 {
			return fmt.Errorf("%w: %s", ErrArchiveTampered, entry.File)
		}
	}
	return nil
}
