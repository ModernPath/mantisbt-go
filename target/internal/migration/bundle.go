// Package migration is the Migration context: the staging bundle and its
// manifest, transform version 1, the key map, runs, checkpoints and
// exceptions of `mantis import`. Epic 974.
package migration

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// ToolVersion names the extraction tool recorded in each manifest.
	ToolVersion = "mantis-import/1"
	// TransformVersion is the versioned transform the loader applies.
	TransformVersion = 1
	// LegacySchemaVersion is the only legacy `database_version` extraction reads.
	LegacySchemaVersion = 215

	ManifestFile = "manifest.json"
	ReceiptFile  = "receipt.json"
	rowsDir      = "rows"
	filesDir     = "files"
)

// Entity groups in load order. SR-379 c:8f011ba0
const (
	GroupActors        = "actors"
	GroupProjects      = "projects"
	GroupHierarchy     = "hierarchy"
	GroupCategories    = "categories"
	GroupCategoryCopy  = "category_copy"
	GroupMemberships   = "memberships"
	GroupIssues        = "issues"
	GroupHistory       = "history"
	GroupNotes         = "notes"
	GroupRelationships = "relationships"
	GroupMonitors      = "monitors"
	GroupAttachments   = "attachments"
)

// Groups lists the manifest groups in dependency order. category_copy is a
// key-map group only and never a manifest group.
var Groups = []string{
	GroupActors, GroupProjects, GroupHierarchy, GroupCategories, GroupMemberships,
	GroupIssues, GroupHistory, GroupNotes, GroupRelationships, GroupMonitors, GroupAttachments,
}

// keyFields are the source primary key columns of each group.
var keyFields = map[string][]string{
	GroupActors:        {"id"},
	GroupProjects:      {"id"},
	GroupHierarchy:     {"parent_id", "child_id"},
	GroupCategories:    {"id"},
	GroupMemberships:   {"project_id", "user_id"},
	GroupIssues:        {"id"},
	GroupHistory:       {"id"},
	GroupNotes:         {"id"},
	GroupRelationships: {"id"},
	GroupMonitors:      {"bug_id", "user_id"},
	GroupAttachments:   {"id"},
}

// Row is one projected source row.
type Row map[string]any

// SourceKey derives a row's source key from its key columns, so a changed
// key column changes the key the manifest is checked against.
func SourceKey(group string, row Row) (string, error) {
	fields, ok := keyFields[group]
	if !ok {
		return "", fmt.Errorf("unknown entity group %q", group)
	}
	parts := make([]string, 0, len(fields))
	for _, field := range fields {
		value, ok := row[field]
		if !ok || value == nil {
			return "", fmt.Errorf("%s row has no %s", group, field)
		}
		parts = append(parts, fmt.Sprint(value))
	}
	return strings.Join(parts, ":"), nil
}

// Canonical encodes a value as UTF-8 JSON with sorted object keys, compact
// separators and no HTML escaping. SR-378 c:2c0d01d8
func Canonical(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buffer.Bytes(), "\n"), nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// RowDigest is the SHA-256 of a row's canonical JSON.
func RowDigest(row Row) (string, error) {
	data, err := Canonical(row)
	if err != nil {
		return "", err
	}
	return digest(data), nil
}

// ManifestRow is one source key and its row digest.
type ManifestRow struct {
	Key    string `json:"key"`
	SHA256 string `json:"sha256"`
}

// ManifestGroup is a group's count, key/digest pairs and group digest.
type ManifestGroup struct {
	Count  int           `json:"count"`
	SHA256 string        `json:"sha256"`
	Rows   []ManifestRow `json:"rows"`
}

// ManifestAttachment describes one attachment's bytes. SR-378 c:3cfa80c6
type ManifestAttachment struct {
	Key       string `json:"key"`
	IssueKey  string `json:"issue_key"`
	NoteKey   string `json:"note_key"`
	Filename  string `json:"filename"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
}

// ManifestException is a source row the extraction could not stage.
type ManifestException struct {
	Group  string `json:"group"`
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// Snapshot records the observed extraction transaction settings.
type Snapshot struct {
	Isolation      string `json:"isolation"`
	ReadOnly       bool   `json:"read_only"`
	TimeZone       string `json:"time_zone"`
	ClientEncoding string `json:"client_encoding"`
}

// Manifest holds no value that depends on when extraction ran. SR-378 c:2c0d01d8
type Manifest struct {
	SourceInstance      string                   `json:"source_instance"`
	LegacySchemaVersion int                      `json:"legacy_schema_version"`
	ToolVersion         string                   `json:"tool_version"`
	TransformVersion    int                      `json:"transform_version"`
	Projects            []int64                  `json:"projects"`
	Snapshot            Snapshot                 `json:"snapshot"`
	Groups              map[string]ManifestGroup `json:"groups"`
	Attachments         []ManifestAttachment     `json:"attachments"`
	Exceptions          []ManifestException      `json:"exceptions"`
}

// Receipt records one extraction run outside the manifest.
type Receipt struct {
	ExtractedAt    string `json:"extracted_at"`
	ManifestSHA256 string `json:"manifest_sha256"`
}

// GroupDigest hashes a group's sorted key and digest pairs.
func GroupDigest(rows []ManifestRow) (string, error) {
	pairs := make([][2]string, 0, len(rows))
	for _, row := range rows {
		pairs = append(pairs, [2]string{row.Key, row.SHA256})
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i][0] < pairs[j][0] })
	data, err := Canonical(pairs)
	if err != nil {
		return "", err
	}
	return digest(data), nil
}

// StagedRow is a row with its key and digest.
type StagedRow struct {
	Key    string
	SHA256 string
	Row    Row
}

// Bundle is a staged extraction.
type Bundle struct {
	Dir            string
	Manifest       Manifest
	ManifestSHA256 string
	Rows           map[string][]StagedRow
}

// AttachmentPath is where a staged attachment's bytes are kept.
func AttachmentPath(dir, key string) string {
	return filepath.Join(dir, filesDir, key+".bin")
}

// WriteBundle writes rows, attachment bytes, the manifest and the receipt
// into a new directory; it leaves nothing at dir when it fails.
func WriteBundle(dir string, manifest Manifest, rows map[string][]Row, files map[string][]byte, extractedAt string) (Bundle, error) {
	if _, err := os.Stat(dir); err == nil {
		return Bundle{}, fmt.Errorf("bundle directory %s already exists", dir)
	}
	staging, err := os.MkdirTemp(filepath.Dir(dir), "."+filepath.Base(dir)+".staging-")
	if err != nil {
		return Bundle{}, err
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(staging)
		}
	}()
	if err := os.MkdirAll(filepath.Join(staging, rowsDir), 0o700); err != nil {
		return Bundle{}, err
	}
	if err := os.MkdirAll(filepath.Join(staging, filesDir), 0o700); err != nil {
		return Bundle{}, err
	}
	manifest.Groups = map[string]ManifestGroup{}
	staged := map[string][]StagedRow{}
	for _, group := range Groups {
		var lines bytes.Buffer
		entries := make([]StagedRow, 0, len(rows[group]))
		for _, row := range rows[group] {
			key, err := SourceKey(group, row)
			if err != nil {
				return Bundle{}, err
			}
			data, err := Canonical(row)
			if err != nil {
				return Bundle{}, err
			}
			entries = append(entries, StagedRow{Key: key, SHA256: digest(data), Row: row})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Key < entries[j].Key })
		manifestRows := make([]ManifestRow, 0, len(entries))
		for i, entry := range entries {
			if i > 0 && entries[i-1].Key == entry.Key {
				return Bundle{}, fmt.Errorf("duplicate %s source key %s", group, entry.Key)
			}
			data, _ := Canonical(entry.Row)
			lines.Write(data)
			lines.WriteByte('\n')
			manifestRows = append(manifestRows, ManifestRow{Key: entry.Key, SHA256: entry.SHA256})
		}
		groupDigest, err := GroupDigest(manifestRows)
		if err != nil {
			return Bundle{}, err
		}
		manifest.Groups[group] = ManifestGroup{Count: len(manifestRows), SHA256: groupDigest, Rows: manifestRows}
		staged[group] = entries
		if err := os.WriteFile(filepath.Join(staging, rowsDir, group+".jsonl"), lines.Bytes(), 0o600); err != nil {
			return Bundle{}, err
		}
	}
	for key, content := range files {
		if err := os.WriteFile(AttachmentPath(staging, key), content, 0o600); err != nil {
			return Bundle{}, err
		}
	}
	if manifest.Attachments == nil {
		manifest.Attachments = []ManifestAttachment{}
	}
	if manifest.Exceptions == nil {
		manifest.Exceptions = []ManifestException{}
	}
	manifestData, err := Canonical(manifest)
	if err != nil {
		return Bundle{}, err
	}
	manifestData = append(manifestData, '\n')
	if err := os.WriteFile(filepath.Join(staging, ManifestFile), manifestData, 0o600); err != nil {
		return Bundle{}, err
	}
	manifestSHA := digest(manifestData)
	receipt, err := Canonical(Receipt{ExtractedAt: extractedAt, ManifestSHA256: manifestSHA})
	if err != nil {
		return Bundle{}, err
	}
	if err := os.WriteFile(filepath.Join(staging, ReceiptFile), append(receipt, '\n'), 0o600); err != nil {
		return Bundle{}, err
	}
	if err := os.Rename(staging, dir); err != nil {
		return Bundle{}, err
	}
	keep = true
	return Bundle{Dir: dir, Manifest: manifest, ManifestSHA256: manifestSHA, Rows: staged}, nil
}

// ErrBundleMismatch is returned when the bundle rows differ from the manifest.
var ErrBundleMismatch = errors.New("bundle does not match its manifest")

// ReadBundle reads a bundle and checks every row's key and digest against
// the manifest before anything is loaded. UR-316 c:bf1a92c0, SR-379
func ReadBundle(dir string) (Bundle, error) {
	manifestData, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return Bundle{}, fmt.Errorf("read bundle manifest: %w", err)
	}
	var manifest Manifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return Bundle{}, fmt.Errorf("parse bundle manifest: %w", err)
	}
	if manifest.TransformVersion != TransformVersion {
		return Bundle{}, fmt.Errorf("bundle transform version %d is not %d", manifest.TransformVersion, TransformVersion)
	}
	if manifest.LegacySchemaVersion != LegacySchemaVersion || strings.TrimSpace(manifest.SourceInstance) == "" {
		return Bundle{}, errors.New("bundle manifest has no supported source identity")
	}
	bundle := Bundle{Dir: dir, Manifest: manifest, ManifestSHA256: digest(manifestData), Rows: map[string][]StagedRow{}}
	for _, group := range Groups {
		expected, ok := manifest.Groups[group]
		if !ok {
			return Bundle{}, fmt.Errorf("%w: group %s is not in the manifest", ErrBundleMismatch, group)
		}
		file, err := os.Open(filepath.Join(dir, rowsDir, group+".jsonl"))
		if err != nil {
			return Bundle{}, fmt.Errorf("read bundle group %s: %w", group, err)
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 0, 1<<20), 1<<30)
		var rows []StagedRow
		for scanner.Scan() {
			decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
			decoder.UseNumber()
			var row Row
			if err := decoder.Decode(&row); err != nil {
				file.Close()
				return Bundle{}, fmt.Errorf("%w: group %s has an unreadable row", ErrBundleMismatch, group)
			}
			key, err := SourceKey(group, row)
			if err != nil {
				file.Close()
				return Bundle{}, fmt.Errorf("%w: %v", ErrBundleMismatch, err)
			}
			sum, err := RowDigest(row)
			if err != nil {
				file.Close()
				return Bundle{}, err
			}
			rows = append(rows, StagedRow{Key: key, SHA256: sum, Row: row})
		}
		file.Close()
		if err := scanner.Err(); err != nil {
			return Bundle{}, err
		}
		if err := compareGroup(group, expected, rows); err != nil {
			return Bundle{}, err
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Key < rows[j].Key })
		bundle.Rows[group] = rows
	}
	return bundle, nil
}

// compareGroup names the first source key whose key or digest differs.
func compareGroup(group string, expected ManifestGroup, rows []StagedRow) error {
	want := make(map[string]string, len(expected.Rows))
	for _, row := range expected.Rows {
		want[row.Key] = row.SHA256
	}
	seen := make(map[string]bool, len(rows))
	sorted := append([]StagedRow(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Key < sorted[j].Key })
	for _, row := range sorted {
		if seen[row.Key] {
			return fmt.Errorf("%w: group %s source key %s appears twice", ErrBundleMismatch, group, row.Key)
		}
		seen[row.Key] = true
		sum, ok := want[row.Key]
		if !ok {
			return fmt.Errorf("%w: group %s source key %s is not in the manifest", ErrBundleMismatch, group, row.Key)
		}
		if sum != row.SHA256 {
			return fmt.Errorf("%w: group %s source key %s digest differs from the manifest", ErrBundleMismatch, group, row.Key)
		}
	}
	keys := make([]string, 0, len(want))
	for key := range want {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !seen[key] {
			return fmt.Errorf("%w: group %s source key %s is missing from the bundle", ErrBundleMismatch, group, key)
		}
	}
	groupDigest, err := GroupDigest(expected.Rows)
	if err != nil {
		return err
	}
	if expected.Count != len(rows) || expected.Count != len(expected.Rows) || groupDigest != expected.SHA256 {
		return fmt.Errorf("%w: group %s count or group digest differs from the manifest", ErrBundleMismatch, group)
	}
	return nil
}

// importNamespace is the UUIDv5 namespace of loaded Go identities.
var importNamespace = [16]byte{0x6d, 0x61, 0x6e, 0x74, 0x69, 0x73, 0x2d, 0x69, 0x6d, 0x70, 0x6f, 0x72, 0x74, 0x2d, 0x76, 0x31}

// TargetID is the UUIDv5 of the source instance, key-map group and source key.
func TargetID(sourceInstance, group, key string) string {
	hash := sha1.New()
	hash.Write(importNamespace[:])
	hash.Write([]byte(sourceInstance + "\x00" + group + "\x00" + key))
	sum := hash.Sum(nil)
	sum[6] = (sum[6] & 0x0f) | 0x50
	sum[8] = (sum[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(sum[:16])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}
