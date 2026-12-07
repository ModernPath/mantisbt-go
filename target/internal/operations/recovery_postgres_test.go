package operations

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// Epic 971 build note: pg_dump receives every libpq parameter of
// MANTIS_MIGRATION_DATABASE_URL in its environment (SR-382 c:4d6e408d).
func TestPGDumpEnvironmentCarriesEveryLibpqParameter(t *testing.T) {
	for _, test := range []struct {
		name, dsn string
		want      []string
		service   string
	}{
		{
			name: "uri",
			dsn: "postgresql://mantis%40ops:p%40ss%2Fword@db1.internal:5433,[2001:db8::1]:5434,db3/mantis%20prod" +
				"?sslmode=verify-full&sslrootcert=/etc/ca.pem&sslcert=/etc/client.crt&sslkey=/etc/client.key" +
				"&connect_timeout=7&target_session_attrs=read-write&application_name=recovery&search_path=mantis_app" +
				"&statement_timeout=0&keepalives_idle=30&pool_max_conns=4",
			want: []string{"PGHOST=db1.internal,2001:db8::1,db3", "PGPORT=5433,5434,", "PGUSER=mantis@ops", "PGPASSWORD=p@ss/word",
				"PGDATABASE=mantis prod", "PGSSLMODE=verify-full", "PGSSLROOTCERT=/etc/ca.pem", "PGSSLCERT=/etc/client.crt",
				"PGSSLKEY=/etc/client.key", "PGCONNECT_TIMEOUT=7", "PGTARGETSESSIONATTRS=read-write", "PGAPPNAME=recovery",
				"PGOPTIONS=-c statement_timeout=0", "PGSERVICE=mantis_recovery"},
			service: "[mantis_recovery]\nkeepalives_idle=30\n",
		},
		{
			name: "keyword_value",
			dsn:  `host=/var/run/postgresql port=5432 dbname=mantis user=migrator password='p a\'ss' sslmode=require options='-c lock_timeout=5s' search_path=mantis_app`,
			want: []string{"PGHOST=/var/run/postgresql", "PGPORT=5432", "PGDATABASE=mantis", "PGUSER=migrator", "PGPASSWORD=p a'ss", "PGSSLMODE=require",
				"PGOPTIONS=-c lock_timeout=5s"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			environment, cleanup, err := pgDumpEnvironment(test.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			for _, want := range test.want {
				if !slices.Contains(environment, want) {
					t.Fatalf("environment %q lacks %q", environment, want)
				}
			}
			for _, entry := range environment {
				if strings.Contains(entry, "search_path") || strings.Contains(entry, "pool_") {
					t.Fatalf("environment carries a driver-only setting: %q", entry)
				}
				if path, found := strings.CutPrefix(entry, "PGSERVICEFILE="); found {
					raw, err := os.ReadFile(path)
					info, statErr := os.Stat(path)
					if err != nil || statErr != nil || string(raw) != test.service || info.Mode().Perm() != 0o600 {
						t.Fatalf("service file %q mode %v, want %q", raw, info.Mode(), test.service)
					}
				}
			}
		})
	}
}
