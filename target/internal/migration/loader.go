package migration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	// DefaultBatchRows bounds one committed batch.
	DefaultBatchRows = 500
	// DefaultBatchBytes bounds the attachment bytes of one batch (64 MiB).
	DefaultBatchBytes = 64 << 20
)

// LoadOptions configure one load.
type LoadOptions struct {
	Schema     string
	BatchRows  int
	BatchBytes int64
	// AfterCommit runs after each committed batch; an error stops the load
	// there as an interrupted process would.
	AfterCommit func(sequence int, group, lastKey string) error
}

// LoadResult describes a finished load.
type LoadResult struct {
	RunID       string
	ResumedFrom string
	Batches     int
}

// ErrRefused marks a load that stopped before writing anything.
var ErrRefused = errors.New("load refused")

// errStopped is returned when AfterCommit stops the load.
var errStopped = errors.New("load stopped after a committed batch")

// CheckImportRole refuses a superuser, a member of another role, the owner
// of the application schema or a role that can create objects in it, and a
// session whose search_path is not the application schema. SR-379 c:9f0c415f
func CheckImportRole(ctx context.Context, conn *pgx.Conn, schema string) error {
	var path, current string
	if err := conn.QueryRow(ctx, `SELECT pg_catalog.current_setting('search_path'), COALESCE(pg_catalog.current_schema(), '')`).Scan(&path, &current); err != nil {
		return fmt.Errorf("%w: unable to verify the application schema", ErrRefused)
	}
	if schema == "" || path != schema || current != schema {
		return fmt.Errorf("%w: the import connection's search_path must be MANTIS_APPLICATION_SCHEMA", ErrRefused)
	}
	var superuser, member, owner, creates bool
	err := conn.QueryRow(ctx, `SELECT r.rolsuper,
		EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m WHERE m.member = r.oid),
		n.nspowner = r.oid,
		pg_catalog.has_schema_privilege(r.oid, n.oid, 'CREATE')
		FROM pg_catalog.pg_roles r CROSS JOIN pg_catalog.pg_namespace n
		WHERE r.rolname = current_user AND n.nspname = $1`, schema).Scan(&superuser, &member, &owner, &creates)
	if err != nil {
		return fmt.Errorf("%w: unable to verify the import role", ErrRefused)
	}
	switch {
	case superuser:
		return fmt.Errorf("%w: the import role must not be a superuser", ErrRefused)
	case member:
		return fmt.Errorf("%w: the import role must not be a member of another role", ErrRefused)
	case owner:
		return fmt.Errorf("%w: the import role must not own the application schema", ErrRefused)
	case creates:
		return fmt.Errorf("%w: the import role must not be able to create objects in the application schema", ErrRefused)
	}
	return nil
}

// lockKey is the migration-writer lock of one application schema. SR-379 c:1d560463
const lockKey = `pg_catalog.hashtextextended('mantis.import.' || pg_catalog.current_database() || ':' || $1, 0)`

// Load writes a verified bundle through the Ports in dependency order, one
// transaction per batch with its key-map entries and checkpoint. SR-379
func Load(ctx context.Context, conn *pgx.Conn, bundle Bundle, actors ActorMap, ports Ports, options LoadOptions) (LoadResult, error) {
	if options.BatchRows <= 0 {
		options.BatchRows = DefaultBatchRows
	}
	if options.BatchBytes <= 0 {
		options.BatchBytes = DefaultBatchBytes
	}
	if err := CheckImportRole(ctx, conn, options.Schema); err != nil {
		return LoadResult{}, err
	}
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_catalog.pg_try_advisory_lock(`+lockKey+`)`, options.Schema).Scan(&locked); err != nil {
		return LoadResult{}, fmt.Errorf("%w: unable to take the migration-writer lock", ErrRefused)
	}
	if !locked {
		return LoadResult{}, fmt.Errorf("%w: another load holds the migration-writer lock of this schema", ErrRefused)
	}
	defer conn.Exec(context.WithoutCancel(ctx), `SELECT pg_catalog.pg_advisory_unlock(`+lockKey+`)`, options.Schema)

	instance := bundle.Manifest.SourceInstance
	// SR-379 c:6335c328 one transform version per source instance and schema.
	var otherVersion bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM migration_runs WHERE source_instance=$1 AND transform_version<>$2)`,
		instance, TransformVersion).Scan(&otherVersion); err != nil {
		return LoadResult{}, fmt.Errorf("%w: unable to read earlier runs: %v", ErrRefused, err)
	}
	if otherVersion {
		return LoadResult{}, fmt.Errorf("%w: the schema holds a run of source instance %s with another transform version", ErrRefused, instance)
	}
	stored, err := readKeyMap(ctx, conn, instance)
	if err != nil {
		return LoadResult{}, err
	}
	resume, err := readResumePoint(ctx, conn, instance, bundle.ManifestSHA256)
	if err != nil {
		return LoadResult{}, err
	}
	stages, err := newPlanner(bundle, stored, actors).plan()
	if err != nil {
		return LoadResult{}, err
	}

	result := LoadResult{RunID: newRunID(), ResumedFrom: resume.runID}
	if _, err := conn.Exec(ctx, `INSERT INTO migration_runs (run_id, source_instance, transform_version, manifest_sha256, status, started_at)
		VALUES ($1, $2, $3, $4, 'running', pg_catalog.clock_timestamp())`, result.RunID, instance, TransformVersion, bundle.ManifestSHA256); err != nil {
		return LoadResult{}, fmt.Errorf("record the load run: %w", err)
	}
	finish := func(status string) {
		conn.Exec(context.WithoutCancel(ctx), `UPDATE migration_runs SET status=$2, finished_at=pg_catalog.clock_timestamp() WHERE run_id=$1`, result.RunID, status)
	}

	skipping := resume.runID != ""
	sequence := 0
	for _, units := range stages {
		if skipping {
			// SR-379 c:aa1561a3 continue after the last committed checkpoint.
			position := -1
			for i, u := range units {
				if u.group == resume.group && u.key == resume.key {
					position = i
				}
			}
			if position < 0 {
				if len(units) > 0 && units[0].group == resume.group {
					skipping = false
				} else {
					continue
				}
			} else {
				units = units[position+1:]
				skipping = false
			}
		}
		for start := 0; start < len(units); {
			end := start
			var size int64
			for end < len(units) && end-start < options.BatchRows && (end == start || size+units[end].bytes <= options.BatchBytes) {
				size += units[end].bytes
				end++
			}
			batch := units[start:end]
			start = end
			sequence++
			if err := commitBatch(ctx, conn, ports, instance, result.RunID, sequence, batch); err != nil {
				var conflict *conflictError
				if errors.As(err, &conflict) {
					// SR-380 c:b0d71277 the batch is rolled back; the conflict is recorded alone.
					recordConflict(ctx, conn, instance, result.RunID, conflict)
					finish("failed")
					return result, fmt.Errorf("conflict: %s source key %s: %v", conflict.group, conflict.key, conflict.err)
				}
				finish("failed")
				return result, err
			}
			result.Batches++
			if options.AfterCommit != nil {
				last := batch[len(batch)-1]
				if err := options.AfterCommit(sequence, last.group, last.key); err != nil {
					return result, fmt.Errorf("%w: %v", errStopped, err)
				}
			}
		}
	}
	finish("completed")
	return result, nil
}

type conflictError struct {
	group, key string
	err        error
}

func (e *conflictError) Error() string { return e.err.Error() }

// commitBatch commits the batch's Go rows, key-map entries, exceptions and
// checkpoint in one transaction. SR-379 c:8f011ba0
func commitBatch(ctx context.Context, conn *pgx.Conn, ports Ports, instance, runID string, sequence int, batch []unit) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	for _, u := range batch {
		for _, s := range u.steps {
			switch s.action {
			case actInsert:
				target, err := s.write(ctx, tx, ports)
				if err != nil {
					if errors.Is(err, ErrConflict) {
						return &conflictError{group: s.group, key: s.key, err: err}
					}
					return fmt.Errorf("write %s source key %s: %w", s.group, s.key, err)
				}
				if _, err := tx.Exec(ctx, `INSERT INTO migration_key_map (source_instance, entity_group, source_key, target_id, payload_sha256, run_id)
					VALUES ($1, $2, $3, $4, $5, $6)`, instance, s.group, s.key, target, s.digest, runID); err != nil {
					return fmt.Errorf("map %s source key %s: %w", s.group, s.key, err)
				}
			case actHold, actChanged:
				if err := insertException(ctx, tx, instance, runID, s.group, s.key, s.reason, s.detail); err != nil {
					return err
				}
			}
		}
	}
	last := batch[len(batch)-1]
	if _, err := tx.Exec(ctx, `INSERT INTO migration_checkpoints (run_id, sequence, entity_group, last_source_key, committed_at)
		VALUES ($1, $2, $3, $4, pg_catalog.clock_timestamp())`, runID, sequence, last.group, last.key); err != nil {
		return fmt.Errorf("record checkpoint: %w", err)
	}
	return tx.Commit(ctx)
}

func insertException(ctx context.Context, tx pgx.Tx, instance, runID, group, sourceKey, reason, detail string) error {
	// SR-380 c:d7d35daa an exception is recorded once per source key and reason.
	_, err := tx.Exec(ctx, `INSERT INTO migration_exceptions (run_id, source_instance, entity_group, source_key, reason, detail, recorded_at)
		VALUES ($1, $2, $3, $4, $5, $6, pg_catalog.clock_timestamp())
		ON CONFLICT (source_instance, entity_group, source_key, reason) DO NOTHING`, runID, instance, group, sourceKey, reason, detail)
	if err != nil {
		return fmt.Errorf("record %s exception %s: %w", group, sourceKey, err)
	}
	return nil
}

func recordConflict(ctx context.Context, conn *pgx.Conn, instance, runID string, conflict *conflictError) {
	ctx = context.WithoutCancel(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(ctx)
	if insertException(ctx, tx, instance, runID, conflict.group, conflict.key, ReasonConflict, conflict.err.Error()) == nil {
		tx.Commit(ctx)
	}
}

func newRunID() string {
	var raw [16]byte
	rand.Read(raw[:])
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(raw[:])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

type resumePoint struct {
	runID, group, key string
}

// readResumePoint finds the last committed checkpoint of an unfinished load
// of the same bundle.
func readResumePoint(ctx context.Context, conn *pgx.Conn, instance, manifestSHA string) (resumePoint, error) {
	var point resumePoint
	var status, sha string
	var group, sourceKey *string
	err := conn.QueryRow(ctx, `SELECT r.run_id::text, r.status, r.manifest_sha256, c.entity_group, c.last_source_key
		FROM migration_runs r
		LEFT JOIN LATERAL (SELECT entity_group, last_source_key FROM migration_checkpoints
			WHERE run_id=r.run_id ORDER BY sequence DESC LIMIT 1) c ON true
		WHERE r.source_instance=$1 ORDER BY r.started_at DESC LIMIT 1`, instance).Scan(&point.runID, &status, &sha, &group, &sourceKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return resumePoint{}, nil
	}
	if err != nil {
		return resumePoint{}, fmt.Errorf("read the last load: %w", err)
	}
	if status == "completed" || sha != manifestSHA || group == nil {
		return resumePoint{}, nil
	}
	point.group, point.key = *group, *sourceKey
	return point, nil
}

func readKeyMap(ctx context.Context, conn *pgx.Conn, instance string) (keyMap, error) {
	rows, err := conn.Query(ctx, `SELECT entity_group, source_key, target_id, payload_sha256 FROM migration_key_map WHERE source_instance=$1`, instance)
	if err != nil {
		return nil, fmt.Errorf("read the key map: %w", err)
	}
	defer rows.Close()
	result := keyMap{}
	for rows.Next() {
		var group, sourceKey string
		var entry keyEntry
		if err := rows.Scan(&group, &sourceKey, &entry.target, &entry.digest); err != nil {
			return nil, err
		}
		if result[group] == nil {
			result[group] = map[string]keyEntry{}
		}
		result[group][sourceKey] = entry
	}
	return result, rows.Err()
}
