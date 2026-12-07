package operations

import (
	"context"
	"runtime"
	"runtime/debug"
	"strconv"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/migrations"
)

// Installation is the allowlisted deployment metadata. Schema is shown only
// by the operator command; no field holds a connection setting.
// SR-356-0 c:6bb8eeab
type Installation struct {
	Revision         string
	Modified         string
	GoVersion        string
	DriverVersion    string
	ServerVersion    string
	MigrationVersion string
	Schema           string
}

const unknown = "unknown"

// Installation reads the build, runtime and database facts.
// UR-295-0 c:90e4a9fc c:83d9db19
func (d Deployment) Installation(ctx context.Context) Installation {
	facts := Installation{Revision: unknown, Modified: unknown, GoVersion: runtime.Version(), DriverVersion: unknown,
		ServerVersion: "unavailable", MigrationVersion: "unavailable", Schema: d.Schema}
	readBuild := d.BuildInfo
	if readBuild == nil {
		readBuild = debug.ReadBuildInfo
	}
	if info, ok := readBuild(); ok && info != nil {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				facts.Revision = setting.Value
			case "vcs.modified":
				facts.Modified = map[string]string{"true": "yes", "false": "no"}[setting.Value]
			}
		}
		if facts.Modified == "" || facts.Revision == unknown {
			facts.Modified = unknown
		}
		for _, dep := range info.Deps {
			if dep.Path == "github.com/jackc/pgx/v5" {
				facts.DriverVersion = "pgx " + dep.Version
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, d.countsLimit())
	defer cancel()
	if d.Connect == nil && (ValidateSchemaName(d.Schema) != nil || validateDatabaseURL(d.DatabaseURL, d.Schema) != nil) {
		return facts
	}
	db, release, err := d.connect(ctx)
	if err != nil {
		return facts
	}
	defer release()
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return facts
	}
	defer tx.Rollback(context.Background())
	if version, err := d.serverVersion()(ctx, tx); err == nil {
		facts.ServerVersion = version
	}
	if packaged, err := migrations.Load(); err == nil {
		if version, err := readMigrationLedger(ctx, tx, packaged.Steps); err == nil {
			facts.MigrationVersion = strconv.Itoa(version)
		}
	}
	return facts
}

// Complete reports whether the database facts could be read.
func (i Installation) Complete() bool {
	return i.ServerVersion != "unavailable" && i.MigrationVersion != "unavailable"
}
