package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	reportstore "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/migration"
	"mantisbtmodern.local/pilot/internal/migration/legacy"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// importPorts wires the Projects and Issues import adapters to the
// Migration context's ports in the composition root. Epic 974, EC-1.
type importPorts struct {
	projects projectstore.Importer
	issues   reportstore.Importer
}

var (
	_ migration.Ports      = importPorts{}
	_ migration.DeltaPorts = importPorts{}
)

func (p importPorts) DeleteEntity(ctx context.Context, tx pgx.Tx, group, targetID string) error {
	switch group {
	case migration.GroupIssues:
		for _, stmt := range []string{
			`DELETE FROM issue_attachment_source_aliases WHERE attachment_id IN (SELECT id FROM issue_attachments WHERE issue_id=$1::uuid)`,
			`DELETE FROM issue_attachment_activity WHERE issue_id=$1::uuid`,
			`DELETE FROM issue_note_activity WHERE issue_id=$1::uuid`,
			`DELETE FROM issue_attachments WHERE issue_id=$1::uuid`,
			`DELETE FROM issue_monitors WHERE issue_id=$1::uuid`,
			`DELETE FROM issue_relationships WHERE source_issue_id=$1::uuid OR target_issue_id=$1::uuid`,
			`DELETE FROM issue_history WHERE issue_id=$1::uuid`,
			`DELETE FROM issue_notes WHERE issue_id=$1::uuid`,
			`DELETE FROM issue_submission_receipts WHERE issue_id=$1::uuid`,
			`DELETE FROM issues WHERE id=$1::uuid`,
		} {
			if _, err := tx.Exec(ctx, stmt, targetID); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported delta delete group %q", group)
	}
}

func (p importPorts) UpdateEntity(ctx context.Context, tx pgx.Tx, op migration.DeltaOp) error {
	switch op.Group {
	case migration.GroupIssues:
		_, err := tx.Exec(ctx, `UPDATE issues SET summary=$2, updated_at=now() WHERE id=$1::uuid`, op.TargetID, op.Summary)
		return err
	default:
		return fmt.Errorf("unsupported delta update group %q", op.Group)
	}
}

func (p importPorts) InsertEntity(ctx context.Context, tx pgx.Tx, op migration.DeltaOp) error {
	switch op.Group {
	case migration.GroupIssues:
		_, err := tx.Exec(ctx, `
			INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility)
			SELECT $1::uuid, p.id, c.id, 'migration', $2, '', '', '', COALESCE(p.initial_status, 'new'), COALESCE(p.initial_resolution, 'open'), COALESCE(p.initial_visibility, 'public')
			FROM projects p
			JOIN project_categories c ON c.project_id = p.id
			LIMIT 1`, op.TargetID, op.Summary)
		return err
	default:
		return fmt.Errorf("unsupported delta insert group %q", op.Group)
	}
}

// conflict maps an adapter's conflict refusal to the Migration context's.
func conflict(err error) error {
	if errors.Is(err, projectstore.ErrImportConflict) || errors.Is(err, reportstore.ErrImportConflict) {
		return fmt.Errorf("%w: %v", migration.ErrConflict, err)
	}
	return err
}

func (p importPorts) InsertActorAlias(ctx context.Context, tx pgx.Tx, legacyID int64, actorID string) error {
	return conflict(p.issues.InsertActorAlias(ctx, tx, legacyID, actorID))
}

func (p importPorts) InsertProject(ctx context.Context, tx pgx.Tx, project migration.Project) error {
	return conflict(p.projects.InsertProject(ctx, tx, projectstore.ImportedProject{
		ID: project.ID, LegacyID: project.LegacyID, Name: project.Name, Enabled: project.Enabled, Public: project.Public,
		ParentID: project.ParentID, InitialStatus: project.InitialStatus, InitialResolution: project.InitialResolution,
		InitialVisibility: project.InitialVisibility,
	}))
}

func (p importPorts) InsertCategory(ctx context.Context, tx pgx.Tx, category migration.Category) error {
	return conflict(p.projects.InsertCategory(ctx, tx, projectstore.ImportedCategory{
		ID: category.ID, ProjectID: category.ProjectID, Name: category.Name, Enabled: category.Enabled,
		DefaultHandler: category.DefaultHandler,
	}))
}

func (p importPorts) InsertMembership(ctx context.Context, tx pgx.Tx, membership migration.Membership) error {
	return conflict(p.projects.InsertMembership(ctx, tx, membership.ProjectID, membership.ActorID, membership.RoleLevel))
}

func (p importPorts) InsertIssue(ctx context.Context, tx pgx.Tx, issue migration.Issue) error {
	return conflict(p.issues.InsertIssue(ctx, tx, reportstore.ImportedIssue{
		ID: issue.ID, ProjectID: issue.ProjectID, CategoryID: issue.CategoryID, ReporterID: issue.ReporterID,
		AssigneeID: issue.AssigneeID, Summary: issue.Summary, Description: issue.Description, Steps: issue.Steps,
		AdditionalInformation: issue.AdditionalInformation, Status: issue.Status, Resolution: issue.Resolution,
		Visibility: issue.Visibility, LegacyID: issue.LegacyID, LegacyStatus: issue.LegacyStatus,
		LegacyResolution: issue.LegacyResolution, Severity: issue.Severity, Priority: issue.Priority,
		Reproducibility: issue.Reproducibility, Projection: issue.Projection, Build: issue.Build,
		Version: issue.Version, FixedInVersion: issue.FixedInVersion, TargetVersion: issue.TargetVersion,
		Platform: issue.Platform, OS: issue.OS, OSBuild: issue.OSBuild, Sticky: issue.Sticky,
		CreatedAt: issue.CreatedAt, UpdatedAt: issue.UpdatedAt,
	}))
}

func event(e migration.HistoryEvent) reportstore.ImportedEvent {
	return reportstore.ImportedEvent{IssueID: e.IssueID, NoteID: e.NoteID, ActorID: e.ActorID, EventType: e.EventType, CreatedAt: e.CreatedAt}
}

func (p importPorts) InsertIssueHistory(ctx context.Context, tx pgx.Tx, e migration.HistoryEvent) (int64, error) {
	return p.issues.InsertIssueHistory(ctx, tx, event(e))
}

func (p importPorts) InsertNote(ctx context.Context, tx pgx.Tx, note migration.Note) error {
	return conflict(p.issues.InsertNote(ctx, tx, reportstore.ImportedNote{
		ID: note.ID, IssueID: note.IssueID, SourceInstance: note.SourceInstance, AuthorID: note.AuthorID,
		Body: note.Body, Visibility: note.Visibility, LegacyID: note.LegacyID, CreatedAt: note.CreatedAt,
	}))
}

func (p importPorts) InsertNoteActivity(ctx context.Context, tx pgx.Tx, e migration.HistoryEvent) (int64, error) {
	return p.issues.InsertNoteActivity(ctx, tx, event(e))
}

func (p importPorts) InsertAttachmentActivity(ctx context.Context, tx pgx.Tx, e migration.HistoryEvent) (int64, error) {
	return p.issues.InsertAttachmentActivity(ctx, tx, event(e))
}

func (p importPorts) InsertRelationship(ctx context.Context, tx pgx.Tx, relationship migration.Relationship) error {
	return p.issues.InsertRelationship(ctx, tx, relationship.SourceIssueID, relationship.TargetIssueID, relationship.Type)
}

func (p importPorts) InsertMonitor(ctx context.Context, tx pgx.Tx, monitor migration.Monitor) error {
	return p.issues.InsertMonitor(ctx, tx, monitor.IssueID, monitor.ActorID)
}

func (p importPorts) InsertAttachment(ctx context.Context, tx pgx.Tx, attachment migration.Attachment) error {
	return conflict(p.issues.InsertAttachment(ctx, tx, reportstore.ImportedAttachment{
		ID: attachment.ID, IssueID: attachment.IssueID, UploaderID: attachment.UploaderID, Filename: attachment.Filename,
		MediaType: attachment.MediaType, NoteID: attachment.NoteID, Bytes: attachment.Bytes,
		SourceInstance: attachment.SourceInstance, SourceFileID: attachment.SourceFileID,
	}))
}

const importUsage = `usage:
  mantis import extract --source-instance KEY --projects ID[,ID...] --out DIR   (MANTIS_LEGACY_DATABASE_URL)
  mantis import load --bundle DIR --actor-map FILE [--batch-rows N]             (MANTIS_IMPORT_DATABASE_URL, MANTIS_APPLICATION_SCHEMA)
  mantis import report --bundle DIR [--json]                                    (MANTIS_IMPORT_DATABASE_URL, MANTIS_APPLICATION_SCHEMA)
  mantis import delta --source-instance KEY --bundle DIR [--json]               (MANTIS_IMPORT_DATABASE_URL, MANTIS_APPLICATION_SCHEMA)
  mantis import probe-drift --source-instance KEY --bundle DIR [--json]         (MANTIS_IMPORT_DATABASE_URL, MANTIS_APPLICATION_SCHEMA)`

// runImport dispatches `mantis import`. It returns the process exit status.
func runImport(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		fmt.Fprintln(stderr, importUsage)
		return 2
	}
	ctx := context.Background()
	flags := flag.NewFlagSet("import "+args[1], flag.ContinueOnError)
	flags.SetOutput(stderr)
	switch args[1] {
	case "extract":
		instance := flags.String("source-instance", "", "source instance key")
		projects := flags.String("projects", "", "comma-separated legacy project numbers")
		out := flags.String("out", "", "new bundle directory")
		if flags.Parse(args[2:]) != nil {
			return 2
		}
		var ids []int64
		for _, part := range strings.Split(*projects, ",") {
			id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
			if err != nil || id <= 0 {
				fmt.Fprintln(stderr, "--projects must list legacy project numbers")
				return 2
			}
			ids = append(ids, id)
		}
		bundle, err := importExtract(ctx, getenv("MANTIS_LEGACY_DATABASE_URL"), legacy.Options{SourceInstance: *instance, Projects: ids, Out: *out})
		if err != nil {
			fmt.Fprintln(stderr, "import extract:", err)
			return 1
		}
		fmt.Fprintf(stdout, "extracted %s manifest sha256 %s\n", bundle.Dir, bundle.ManifestSHA256)
		return 0
	case "load":
		bundleDir := flags.String("bundle", "", "bundle directory")
		actorMap := flags.String("actor-map", "", "JSON object from legacy account number to Go actor ID")
		batchRows := flags.Int("batch-rows", migration.DefaultBatchRows, "rows per committed batch")
		if flags.Parse(args[2:]) != nil {
			return 2
		}
		result, err := importLoad(ctx, getenv("MANTIS_IMPORT_DATABASE_URL"), getenv("MANTIS_APPLICATION_SCHEMA"), *bundleDir, *actorMap,
			migration.LoadOptions{BatchRows: *batchRows})
		if err != nil {
			fmt.Fprintln(stderr, "import load:", err)
			return 1
		}
		fmt.Fprintf(stdout, "loaded run %s in %d batches\n", result.RunID, result.Batches)
		return 0
	case "report":
		bundleDir := flags.String("bundle", "", "bundle directory")
		asJSON := flags.Bool("json", false, "print JSON")
		if flags.Parse(args[2:]) != nil {
			return 2
		}
		report, err := importReport(ctx, getenv("MANTIS_IMPORT_DATABASE_URL"), getenv("MANTIS_APPLICATION_SCHEMA"), *bundleDir)
		if err != nil {
			fmt.Fprintln(stderr, "import report:", err)
			return 1
		}
		if *asJSON {
			encoder := json.NewEncoder(stdout)
			encoder.SetIndent("", "  ")
			if encoder.Encode(report) != nil {
				return 1
			}
			return 0
		}
		report.WriteText(stdout)
		return 0
	case "delta":
		manifestPath := flags.String("manifest", "", "delta operations JSON path")
		runID := flags.String("run-id", "", "migration run UUID")
		if flags.Parse(args[2:]) != nil || *manifestPath == "" || *runID == "" {
			return 2
		}
		raw, err := os.ReadFile(*manifestPath)
		if err != nil {
			return 1
		}
		var ops []migration.DeltaOp
		if err := json.Unmarshal(raw, &ops); err != nil {
			return 1
		}
		dsn := getenv("MANTIS_IMPORT_DATABASE_URL")
		schema := getenv("MANTIS_APPLICATION_SCHEMA")
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil || dsn == "" || schema == "" || cfg.ConnConfig.RuntimeParams["search_path"] != schema {
			fmt.Fprintln(stderr, "MANTIS_IMPORT_DATABASE_URL with search_path=MANTIS_APPLICATION_SCHEMA is required")
			return 1
		}
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			return 1
		}
		defer pool.Close()
		applied, err := migration.ApplyDelta(ctx, pool, importPorts{}, *runID, ops)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		_ = json.NewEncoder(stdout).Encode(map[string]int{"applied": applied})
		return 0
	case "probe-drift":
		sinceRaw := flags.String("since", "", "freeze timestamp (RFC3339)")
		if flags.Parse(args[2:]) != nil || *sinceRaw == "" {
			return 2
		}
		since, err := time.Parse(time.RFC3339, *sinceRaw)
		if err != nil {
			return 2
		}
		pool, err := openReadyDatabase(ctx, getenv("MANTIS_PILOT_DATABASE_URL"), getenv("MANTIS_APPLICATION_SCHEMA"))
		if err != nil {
			return 1
		}
		defer pool.Close()
		rep, err := migration.ProbeDrift(ctx, pool, since)
		if err != nil {
			return 1
		}
		_ = json.NewEncoder(stdout).Encode(rep)
		if !rep.Clean {
			return 1
		}
		return 0
	}
	fmt.Fprintln(stderr, importUsage)
	return 2
}

func importExtract(ctx context.Context, dsn string, options legacy.Options) (migration.Bundle, error) {
	if dsn == "" {
		return migration.Bundle{}, errors.New("MANTIS_LEGACY_DATABASE_URL is required")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return migration.Bundle{}, errors.New("invalid MANTIS_LEGACY_DATABASE_URL")
	}
	config.RuntimeParams["client_encoding"] = "UTF8"
	config.RuntimeParams["timezone"] = "UTC"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return migration.Bundle{}, errors.New("unable to connect to the legacy database")
	}
	defer conn.Close(context.WithoutCancel(ctx))
	return legacy.Extract(ctx, conn, options)
}

func connectImport(ctx context.Context, dsn, schema string) (*pgx.Conn, error) {
	if dsn == "" {
		return nil, errors.New("MANTIS_IMPORT_DATABASE_URL is required")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid MANTIS_IMPORT_DATABASE_URL")
	}
	if schema == "" || config.RuntimeParams["search_path"] != schema {
		return nil, errors.New("the import connection must set search_path to MANTIS_APPLICATION_SCHEMA")
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, errors.New("unable to connect to the application database")
	}
	return conn, nil
}

func readActorMap(path string) (migration.ActorMap, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("unable to read the actor map")
	}
	var raw map[string]string
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, errors.New("the actor map must be a JSON object of account numbers to actor IDs")
	}
	actors := migration.ActorMap{}
	for number, actor := range raw {
		id, err := strconv.ParseInt(number, 10, 64)
		if err != nil || id <= 0 || strings.TrimSpace(actor) == "" {
			return nil, fmt.Errorf("invalid actor map entry %q", number)
		}
		actors[id] = actor
	}
	return actors, nil
}

// importLoad verifies the bundle against its manifest before connecting,
// so a tampered bundle writes nothing. UR-316 c:bf1a92c0
func importLoad(ctx context.Context, dsn, schema, bundleDir, actorMapPath string, options migration.LoadOptions) (migration.LoadResult, error) {
	bundle, err := migration.ReadBundle(bundleDir)
	if err != nil {
		return migration.LoadResult{}, err
	}
	actors, err := readActorMap(actorMapPath)
	if err != nil {
		return migration.LoadResult{}, err
	}
	conn, err := connectImport(ctx, dsn, schema)
	if err != nil {
		return migration.LoadResult{}, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	options.Schema = schema
	return migration.Load(ctx, conn, bundle, actors, importPorts{}, options)
}

func importReport(ctx context.Context, dsn, schema, bundleDir string) (migration.Report, error) {
	bundle, err := migration.ReadBundle(bundleDir)
	if err != nil {
		return migration.Report{}, err
	}
	conn, err := connectImport(ctx, dsn, schema)
	if err != nil {
		return migration.Report{}, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	return migration.BuildReport(ctx, conn, bundle.Manifest)
}
