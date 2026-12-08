package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ReconcileDisposition is the explicit migration disposition for a source key.
type ReconcileDisposition string

const (
	DispositionImported ReconcileDisposition = "imported"
	DispositionArchived ReconcileDisposition = "archived"
	DispositionExcluded ReconcileDisposition = "excluded"
	DispositionHeld     ReconcileDisposition = "held"
)

// ReconcileEntry describes one source entity in the extraction manifest.
type ReconcileEntry struct {
	Group       string               `json:"group"`
	SourceKey   string               `json:"source_key"`
	TargetID    string               `json:"target_id,omitempty"`
	Disposition ReconcileDisposition `json:"disposition"`
	FieldDigest string               `json:"field_digest,omitempty"`
	FileSHA256  string               `json:"file_sha256,omitempty"`
	RoleLevel   *int16               `json:"role_level,omitempty"`
	Cardinality *int                 `json:"cardinality,omitempty"`
}

// ReconcileManifest is the expected source-to-target manifest checked by Epic 975.
type ReconcileManifest struct {
	SourceInstance string           `json:"source_instance"`
	Entries        []ReconcileEntry `json:"entries"`
}

// ReconcileMismatch records one discrepancy between manifest and PostgreSQL.
type ReconcileMismatch struct {
	Group     string `json:"group"`
	SourceKey string `json:"source_key,omitempty"`
	TargetID  string `json:"target_id,omitempty"`
	Kind      string `json:"kind"`
	Detail    string `json:"detail"`
}

// ReconcileReport summarizes bidirectional reconciliation results.
type ReconcileReport struct {
	OK           bool                `json:"ok"`
	Counts       map[string]int      `json:"counts"`
	Dispositions map[string]int      `json:"dispositions"`
	Mismatches   []ReconcileMismatch `json:"mismatches,omitempty"`
}

// Reconcile compares manifest entries, dispositions, canonical field digests,
// role levels, relationship cardinality, named filters and attachment SHA-256
// digests against PostgreSQL inside one RepeatableRead ReadOnly snapshot.
func Reconcile(ctx context.Context, pool *pgxpool.Pool, manifest ReconcileManifest) (ReconcileReport, error) {
	report := ReconcileReport{
		Counts:       make(map[string]int),
		Dispositions: make(map[string]int),
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return report, err
	}
	defer tx.Rollback(ctx)

	seenSource := make(map[string]bool)
	seenTarget := make(map[string]bool)
	expectedImported := make(map[string]map[string]bool)

	for _, entry := range manifest.Entries {
		if entry.Group == "" || entry.SourceKey == "" {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{
				Group: entry.Group, SourceKey: entry.SourceKey, Kind: "unaccounted_source_key", Detail: "missing group or source_key",
			})
			continue
		}
		srcID := entry.Group + ":" + entry.SourceKey
		if seenSource[srcID] {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{
				Group: entry.Group, SourceKey: entry.SourceKey, Kind: "duplicate_source_key", Detail: "duplicate source key in manifest",
			})
			continue
		}
		seenSource[srcID] = true
		report.Counts[entry.Group]++
		report.Dispositions[string(entry.Disposition)]++

		switch entry.Disposition {
		case DispositionImported, DispositionArchived, DispositionExcluded, DispositionHeld:
		default:
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{
				Group: entry.Group, SourceKey: entry.SourceKey, Kind: "invalid_disposition", Detail: string(entry.Disposition),
			})
			continue
		}

		if entry.Disposition != DispositionImported {
			continue
		}
		if entry.TargetID == "" {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{
				Group: entry.Group, SourceKey: entry.SourceKey, Kind: "missing_target_id", Detail: "imported entry requires target_id",
			})
			continue
		}
		tgtKey := entry.Group + ":" + entry.TargetID
		if seenTarget[tgtKey] {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{
				Group: entry.Group, SourceKey: entry.SourceKey, TargetID: entry.TargetID, Kind: "duplicate_target_key", Detail: "duplicate target_id in manifest",
			})
			continue
		}
		seenTarget[tgtKey] = true
		if expectedImported[entry.Group] == nil {
			expectedImported[entry.Group] = make(map[string]bool)
		}
		expectedImported[entry.Group][entry.TargetID] = true

		if err := verifyImportedEntry(ctx, tx, entry, &report); err != nil {
			return report, err
		}
	}

	// Reverse direction: ensure no unexpected target rows exist for all imported groups.
	for _, grp := range []string{"actors", "projects", "memberships", "issues", "history", "relationships", "filters", "attachments"} {
		if err := checkUnexpectedTargetRows(ctx, tx, grp, expectedImported[grp], &report); err != nil {
			return report, err
		}
	}

	report.OK = len(report.Mismatches) == 0
	return report, nil
}

func verifyImportedEntry(ctx context.Context, tx pgx.Tx, e ReconcileEntry, report *ReconcileReport) error {
	switch e.Group {
	case "actors":
		var actorID string
		err := tx.QueryRow(ctx, `SELECT actor_id FROM legacy_actor_aliases WHERE legacy_actor_id=$1::integer`, e.SourceKey).Scan(&actorID)
		if err == pgx.ErrNoRows || (err == nil && actorID != e.TargetID) {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "actor_mismatch", Detail: "missing or mismatched legacy_actor_aliases"})
			return nil
		}
		return err
	case "projects":
		var name string
		var enabled, isPublic bool
		err := tx.QueryRow(ctx, `SELECT name, enabled, is_public FROM projects WHERE id=$1::uuid`, e.TargetID).Scan(&name, &enabled, &isPublic)
		if err == pgx.ErrNoRows {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "missing_target_row", Detail: "project not found"})
			return nil
		}
		if err != nil {
			return err
		}
		if e.FieldDigest != "" {
			got := canonicalDigest(map[string]any{"name": name, "enabled": enabled, "is_public": isPublic})
			if got != e.FieldDigest {
				report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "digest_mismatch", Detail: fmt.Sprintf("got %s want %s", got, e.FieldDigest)})
			}
		}
	case "memberships":
		// TargetID formatted as "<project_uuid>:<actor_id>"
		var roleLevel int16
		var projID, actorID string
		if n, _ := fmt.Sscanf(e.TargetID, "%36s:%s", &projID, &actorID); n != 2 {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "invalid_target_id", Detail: "expected <project_uuid>:<actor_id>"})
			return nil
		}
		err := tx.QueryRow(ctx, `SELECT COALESCE(role_level, 0) FROM project_members WHERE project_id=$1::uuid AND actor_id=$2`, projID, actorID).Scan(&roleLevel)
		if err == pgx.ErrNoRows {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "missing_target_row", Detail: "membership not found"})
			return nil
		}
		if err != nil {
			return err
		}
		if e.RoleLevel != nil && *e.RoleLevel != roleLevel {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "role_mismatch", Detail: fmt.Sprintf("got %d want %d", roleLevel, *e.RoleLevel)})
		}
	case "issues":
		var summary, description, status, visibility string
		err := tx.QueryRow(ctx, `SELECT summary, description, status, visibility FROM issues WHERE id=$1::uuid`, e.TargetID).Scan(&summary, &description, &status, &visibility)
		if err == pgx.ErrNoRows {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "missing_target_row", Detail: "issue not found"})
			return nil
		}
		if err != nil {
			return err
		}
		if e.FieldDigest != "" {
			got := canonicalDigest(map[string]any{"summary": summary, "description": description, "status": status, "visibility": visibility})
			if got != e.FieldDigest {
				report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "digest_mismatch", Detail: fmt.Sprintf("got %s want %s", got, e.FieldDigest)})
			}
		}
	case "history":
		rows, err := tx.Query(ctx, `SELECT actor_id, event_type FROM issue_history WHERE issue_id=$1::uuid ORDER BY id ASC`, e.TargetID)
		if err != nil {
			return err
		}
		var tuples []map[string]any
		for rows.Next() {
			var actorID, eventType string
			if err := rows.Scan(&actorID, &eventType); err != nil {
				rows.Close()
				return err
			}
			tuples = append(tuples, map[string]any{"actor_id": actorID, "event_type": eventType})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if e.Cardinality != nil && len(tuples) != *e.Cardinality {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "cardinality_mismatch", Detail: fmt.Sprintf("history count got %d want %d", len(tuples), *e.Cardinality)})
		}
		if e.FieldDigest != "" {
			got := canonicalDigest(map[string]any{"tuples": tuples})
			if got != e.FieldDigest {
				report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "digest_mismatch", Detail: fmt.Sprintf("ordered history digest got %s want %s", got, e.FieldDigest)})
			}
		}
	case "relationships":
		var count int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM issue_relationships WHERE source_issue_id=$1::uuid`, e.TargetID).Scan(&count)
		if err != nil {
			return err
		}
		if e.Cardinality != nil && count != *e.Cardinality {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "cardinality_mismatch", Detail: fmt.Sprintf("relationship count got %d want %d", count, *e.Cardinality)})
		}
	case "filters":
		var name string
		var isPublic bool
		err := tx.QueryRow(ctx, `SELECT name, is_public FROM workspace_named_filters WHERE id=$1::uuid`, e.TargetID).Scan(&name, &isPublic)
		if err == pgx.ErrNoRows {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "missing_target_row", Detail: "named filter not found"})
			return nil
		}
		if err != nil {
			return err
		}
		if e.FieldDigest != "" {
			got := canonicalDigest(map[string]any{"name": name, "is_public": isPublic})
			if got != e.FieldDigest {
				report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "digest_mismatch", Detail: fmt.Sprintf("got %s want %s", got, e.FieldDigest)})
			}
		}
	case "attachments":
		var data []byte
		err := tx.QueryRow(ctx, `SELECT bytes FROM issue_attachments WHERE id=$1::uuid`, e.TargetID).Scan(&data)
		if err == pgx.ErrNoRows {
			report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "missing_target_row", Detail: "attachment not found"})
			return nil
		}
		if err != nil {
			return err
		}
		if e.FileSHA256 != "" {
			sum := sha256.Sum256(data)
			got := hex.EncodeToString(sum[:])
			if got != e.FileSHA256 {
				report.Mismatches = append(report.Mismatches, ReconcileMismatch{Group: e.Group, SourceKey: e.SourceKey, TargetID: e.TargetID, Kind: "sha256_mismatch", Detail: fmt.Sprintf("got %s want %s", got, e.FileSHA256)})
			}
		}
	}
	return nil
}

func checkUnexpectedTargetRows(ctx context.Context, tx pgx.Tx, group string, expected map[string]bool, report *ReconcileReport) error {
	var query string
	switch group {
	case "actors":
		query = `SELECT actor_id FROM legacy_actor_aliases`
	case "projects":
		query = `SELECT id::text FROM projects`
	case "memberships":
		query = `SELECT project_id::text || ':' || actor_id FROM project_members`
	case "issues":
		query = `SELECT id::text FROM issues`
	case "history":
		query = `SELECT DISTINCT issue_id::text FROM issue_history`
	case "relationships":
		query = `SELECT DISTINCT source_issue_id::text FROM issue_relationships`
	case "filters":
		query = `SELECT id::text FROM workspace_named_filters`
	case "attachments":
		query = `SELECT id::text FROM issue_attachments`
	default:
		return nil
	}
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	var unexpected []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if expected == nil || !expected[id] {
			unexpected = append(unexpected, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sort.Strings(unexpected)
	for _, id := range unexpected {
		report.Mismatches = append(report.Mismatches, ReconcileMismatch{
			Group: group, TargetID: id, Kind: "unexpected_target_row", Detail: "target row not accounted for in manifest",
		})
	}
	return nil
}

// CanonicalFieldDigest returns the deterministic SHA-256 hex digest of a
// map of canonical field values for reconciliation manifests.
func CanonicalFieldDigest(fields map[string]any) string {
	return canonicalDigest(fields)
}

func canonicalDigest(fields map[string]any) string {
	raw, _ := json.Marshal(fields)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
