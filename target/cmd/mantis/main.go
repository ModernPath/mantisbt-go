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

	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	reportstore "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	queuestore "mantisbtmodern.local/pilot/internal/reporting/postgres"
	"mantisbtmodern.local/pilot/internal/transport/web"
)

func main() {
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
		pool, err := pgxpool.New(ctx, databaseURL)
		if err == nil {
			err = pool.Ping(ctx)
		}
		cancel()
		if err != nil {
			log.Fatal("could not connect to pilot database")
		}
		defer pool.Close()
		reader := projectstore.New(pool)
		handler.AttachProjects(reader)
		handler.AttachReportOptions(reader)
		issueReader := reportstore.NewIssueReader(pool, reader, app.IssueProfiles{Identity: sessions})
		handler.AttachIssueRead(issues.NewReading(issueReader))
		if err := handler.AttachNoteCreation(issueReader); err != nil {
			log.Fatal("could not initialize issue note creation")
		}
		if err := handler.AttachNoteEditing(issueReader); err != nil {
			log.Fatal("could not initialize issue note editing")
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
		if err := handler.AttachCompatibilityFilters(filterConfig, queuestore.FilterStore{Pool: pool, AuthorizeProject: queueAccess.Project}, queue); err != nil {
			log.Fatal("could not initialize compatibility filters")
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
