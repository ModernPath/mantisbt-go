package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	identitypg "mantisbtmodern.local/pilot/internal/identity/postgres"
	"mantisbtmodern.local/pilot/internal/issues"
	reportstore "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/operations"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	queuestore "mantisbtmodern.local/pilot/internal/reporting/postgres"
	"mantisbtmodern.local/pilot/internal/transport/web"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if len(os.Args) != 3 {
			log.Fatal("usage: mantis migrate plan|apply")
		}
		if err := operations.RunMigration(context.Background(), os.Stdout, os.Args[2], os.Getenv("MANTIS_MIGRATION_DATABASE_URL"), os.Getenv("MANTIS_APPLICATION_SCHEMA")); err != nil {
			log.Fatal(err)
		}
		return
	}

	listen := flag.String("listen", "127.0.0.1:8443", "HTTPS listen address")
	authority := flag.String("authority", "localhost:8443", "canonical browser Host including any nondefault port")
	cert := flag.String("tls-cert", "", "TLS certificate file")
	key := flag.String("tls-key", "", "TLS private key file")
	accountFile := flag.String("accounts", "", "JSON file with disposable pilot account verifiers")
	flag.Parse()

	if *cert == "" || *key == "" || *accountFile == "" {
		log.Fatal("TLS certificate, TLS key and pilot account file are required")
	}
	origin, err := browserOrigin(*authority)
	if err != nil {
		log.Fatal(err)
	}
	accounts, err := readAccounts(*accountFile)
	if err != nil {
		log.Fatal(err)
	}
	sessions, err := identity.New(accounts, time.Now)
	if err != nil {
		log.Fatal(err)
	}
	handler := web.New(sessions, *authority, origin)
	if databaseURL := os.Getenv("MANTIS_PILOT_DATABASE_URL"); databaseURL != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		pool, err := openReadyDatabase(ctx, databaseURL, os.Getenv("MANTIS_APPLICATION_SCHEMA"))
		cancel()
		if err != nil {
			log.Fatal(err)
		}
		defer pool.Close()
		reader := projectstore.New(pool)
		handler.AttachProjects(reader)
		handler.AttachProjectAdmin(projectstore.NewGovernance(pool))
		membership := projectstore.NewMembership(pool, func(actorID string) bool {
			_, ok := sessions.Profile(actorID)
			return ok
		})
		handler.AttachProjectMembership(membership)
		handler.AttachSiteRoleReader(membership)
		handler.AttachProjectMetadata(projectstore.NewMetadata(pool))
		handler.AttachWorkflowAdmin(reportstore.NewWorkflow(pool))
		handler.AttachReportOptions(reader)
		issueReader := reportstore.NewIssueReader(pool, reader, app.IssueProfiles{Identity: sessions})
		handler.AttachIssueRead(issues.NewReading(issueReader))
		handler.AttachAttachmentReader(issueReader)
		if err := handler.AttachAttachmentUpload(issueReader); err != nil {
			log.Fatal("could not initialize issue attachment upload")
		}
		if err := handler.AttachAttachmentRemoval(issueReader); err != nil {
			log.Fatal("could not initialize issue attachment removal")
		}
		if err := handler.AttachNoteCreation(issueReader); err != nil {
			log.Fatal("could not initialize issue note creation")
		}
		if err := handler.AttachNoteEditing(issueReader); err != nil {
			log.Fatal("could not initialize issue note editing")
		}
		if err := handler.AttachNoteVisibility(issueReader); err != nil {
			log.Fatal("could not initialize issue note visibility")
		}
		if err := handler.AttachNoteDeletion(issueReader); err != nil {
			log.Fatal("could not initialize issue note removal")
		}
		pageSize := 20
		if setting := os.Getenv("MANTIS_PILOT_COMPAT_PAGE_SIZE"); setting != "" {
			pageSize, err = strconv.Atoi(setting)
			if err != nil || pageSize < 0 || strconv.Itoa(pageSize) != setting {
				log.Fatal("invalid compatibility page size")
			}
		}
		sticky := false
		if setting := os.Getenv("MANTIS_PILOT_COMPAT_STICKY"); setting != "" {
			sticky, err = strconv.ParseBool(setting)
			if err != nil {
				log.Fatal("invalid compatibility sticky setting")
			}
		}
		filterConfig, provider := app.PilotCompatibility(pageSize, sticky)
		showRealName := false
		if setting := os.Getenv("MANTIS_PILOT_COMPAT_SHOW_REAL_NAME"); setting != "" {
			showRealName, err = strconv.ParseBool(setting)
			if err != nil {
				log.Fatal("invalid compatibility real-name setting")
			}
		}
		provider.ActorSortLabels = app.PilotActorSortLabels(accounts, showRealName)
		provider.TagDelimiter = os.Getenv("MANTIS_PILOT_COMPAT_TAG_SEPARATOR")
		if !utf8.ValidString(provider.TagDelimiter) {
			log.Fatal("invalid compatibility tag separator")
		}
		if setting := os.Getenv("MANTIS_PILOT_TYPED_FILTER_FIXTURE"); setting != "" {
			enable, err := strconv.ParseBool(setting)
			if err != nil {
				log.Fatal("invalid typed filter fixture setting")
			}
			if enable {
				app.EnablePilotTypedFilterProbe(&filterConfig, &provider)
			}
		}
		queueAccess := app.QueueAccess(reader, issueReader)
		queue := queuestore.NewQueue(pool, queueAccess, provider)
		handler.AttachQueue(queue)
		handler.AttachCSVExporter(queue)
		handler.AttachScopedSettings(app.ScopedSettings{Store: queuestore.NewSettings(pool), DefaultPageSize: pageSize})
		recoveryStore := identitypg.NewRecoveryStore(pool)
		sessions.AttachVerifierStore(recoveryStore)
		handler.AttachRecovery(identity.NewRecoveryService(recoveryStore, nil, sessions, time.Now))
		handler.AttachPreferences(identity.NewPreferenceService(identitypg.NewPreferenceStore(pool), time.Now))
		if err := handler.AttachCompatibilityFilters(filterConfig, queuestore.FilterStore{Pool: pool, AuthorizeProject: queueAccess.Project}, queue); err != nil {
			log.Fatal("could not initialize compatibility filters")
		}
		if err := handler.AttachNamedViews(queuestore.FilterStore{Pool: pool, AuthorizeProject: queueAccess.Project}); err != nil {
			log.Fatal("could not initialize named views")
		}
		if err := handler.AttachReporting(issues.NewReporting(app.ReportingProjects{Reader: reader}, reportstore.New(pool))); err != nil {
			log.Fatal("could not initialize report form")
		}
	}
	server := &http.Server{
		Addr: *listen, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	log.Fatal(server.ListenAndServeTLS(*cert, *key))
}

var errRuntimeSchema = errors.New("the runtime connection's effective PostgreSQL search_path or schema does not match MANTIS_APPLICATION_SCHEMA")

func openReadyDatabase(ctx context.Context, dsn, expected string) (*pgxpool.Pool, error) {
	if err := operations.ValidateSchemaName(expected); err != nil {
		return nil, err
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid MANTIS_PILOT_DATABASE_URL")
	}
	if config.ConnConfig.RuntimeParams["search_path"] != expected {
		return nil, errors.New("the runtime connection must set the expected PostgreSQL search_path explicitly")
	}
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if err := operations.CheckSchema(ctx, conn, expected); err != nil {
			return errRuntimeSchema
		}
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, errors.New("could not initialize the application database pool")
	}
	err = checkReadyDatabase(ctx, pool, expected)
	if err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

func checkReadyDatabase(ctx context.Context, pool *pgxpool.Pool, expected string) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		if errors.Is(err, errRuntimeSchema) {
			return errRuntimeSchema
		}
		return errors.New("could not connect to the application database for readiness")
	}
	defer tx.Rollback(ctx)
	if err := operations.CheckRuntime(ctx, tx, expected); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return errors.New("could not complete the application database readiness check")
	}
	return nil
}

func browserOrigin(authority string) (string, error) {
	u, err := url.Parse("https://" + authority)
	if err != nil || u.Host != authority || u.Hostname() == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		authority != strings.ToLower(authority) || u.Port() == "443" {
		return "", errors.New("invalid canonical browser authority")
	}
	return u.String(), nil
}

func readAccounts(filename string) ([]identity.Account, error) {
	f, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var accounts []identity.Account
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&accounts); err != nil || len(accounts) == 0 {
		return nil, errors.New("invalid pilot account file")
	}
	return accounts, nil
}
