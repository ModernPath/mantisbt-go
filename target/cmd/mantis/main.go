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
	identitypostgres "mantisbtmodern.local/pilot/internal/identity/postgres"
	"mantisbtmodern.local/pilot/internal/issues"
	reportstore "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	queuestore "mantisbtmodern.local/pilot/internal/reporting/postgres"
	"mantisbtmodern.local/pilot/internal/transport/web"
	"mantisbtmodern.local/pilot/internal/triage"
	triagepostgres "mantisbtmodern.local/pilot/internal/triage/postgres"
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
		if os.Getenv("MANTIS_PILOT_HISTORICAL_ATTRIBUTION_REHEARSAL") == "1" {
			issueReader.SetHistoricalActors(identitypostgres.RehearsalAttribution{})
		}
		handler.AttachIssueRead(issues.NewReading(issueReader))
		if os.Getenv("MANTIS_PILOT_TRIAGE_RUNS_REHEARSAL") == "1" {
			catalogue := triagepostgres.NewCatalogue(pool, issueReader)
			reviewer := triage.NewReviewer(catalogue, triage.DeterministicProvider{})
			runs := triage.NewRuns(catalogue, reviewer, triagepostgres.NewRunStore(pool), func(actor string) bool {
				_, active := sessions.Profile(actor)
				return active
			})
			if os.Getenv("MANTIS_PILOT_TRIAGE_DECISIONS_REHEARSAL") == "1" {
				runs.AttachDecisions(triagepostgres.NewDecisionStore(pool, catalogue, issueReader))
			}
			if err := handler.AttachRehearsalTriage(runs); err != nil {
				log.Fatal("could not initialize triage review rehearsal")
			}
			workerContext, stopWorker := context.WithCancel(context.Background())
			defer stopWorker()
			go workTriageReviews(workerContext, runs)
		}
		if os.Getenv("MANTIS_PILOT_NOTE_CREATE_REHEARSAL") == "1" {
			if err := handler.AttachRehearsalNoteCreate(issueReader); err != nil {
				log.Fatal("could not initialize note creation rehearsal")
			}
		}
		if os.Getenv("MANTIS_PILOT_IMPORTED_NOTES_REHEARSAL") == "1" {
			notes := reportstore.NewIssueReader(pool, reader, app.IssueProfiles{Identity: sessions})
			notes.SetHistoricalActors(identitypostgres.RehearsalAttribution{})
			handler.AttachRehearsalIssueNotes(notes)
		}
		editNotes := os.Getenv("MANTIS_PILOT_NOTE_EDIT_REHEARSAL") == "1"
		if editNotes {
			if err := handler.AttachRehearsalNoteEdit(issueReader); err != nil {
				log.Fatal("could not initialize note editing rehearsal")
			}
		}
		changeNoteVisibility := os.Getenv("MANTIS_PILOT_NOTE_VISIBILITY_REHEARSAL") == "1"
		if changeNoteVisibility {
			if err := handler.AttachRehearsalNoteVisibility(issueReader); err != nil {
				log.Fatal("could not initialize note visibility rehearsal")
			}
		}
		deleteNotes := os.Getenv("MANTIS_PILOT_NOTE_DELETE_REHEARSAL") == "1"
		if deleteNotes {
			if err := handler.AttachRehearsalNoteDelete(issueReader); err != nil {
				log.Fatal("could not initialize note removal rehearsal")
			}
		}
		formatText := os.Getenv("MANTIS_PILOT_TEXT_FORMATTING_REHEARSAL") == "1"
		readNoteRevisions := os.Getenv("MANTIS_PILOT_NOTE_REVISIONS_REHEARSAL") == "1"
		if readNoteRevisions {
			var revisions web.RehearsalNoteRevisionReader = issueReader
			if formatText {
				revisions = web.RehearsalNoteRevisionReadFunc(issueReader.ReadNoteRevisionsWithFormatting)
			}
			handler.AttachRehearsalNoteRevisions(revisions)
		}
		importedInspector := editNotes || os.Getenv("MANTIS_PILOT_IMPORTED_INSPECTOR_REHEARSAL") == "1"
		if importedInspector || os.Getenv("MANTIS_PILOT_IMPORTED_ATTACHMENTS_REHEARSAL") == "1" {
			handler.AttachRehearsalIssueAttachments(issueReader)
		}
		if os.Getenv("MANTIS_PILOT_ATTACHMENT_UPLOAD_REHEARSAL") == "1" {
			if err := handler.AttachRehearsalAttachmentUpload(issueReader); err != nil {
				log.Fatal("could not initialize attachment upload rehearsal")
			}
		}
		if os.Getenv("MANTIS_PILOT_ATTACHMENT_REMOVE_REHEARSAL") == "1" {
			if err := handler.AttachRehearsalAttachmentRemoval(issueReader); err != nil {
				log.Fatal("could not initialize attachment removal rehearsal")
			}
		}
		if os.Getenv("MANTIS_PILOT_NUMERIC_JUMP_REHEARSAL") == "1" {
			if err := handler.AttachRehearsalNumericJump(issueReader); err != nil {
				log.Fatal("could not initialize numeric issue jump rehearsal")
			}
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
		if os.Getenv("MANTIS_PILOT_RELATIONSHIP_REHEARSAL") == "1" {
			if err := handler.AttachRehearsalRelationships(issueReader); err != nil {
				log.Fatal("could not initialize relationship rehearsal")
			}
			queueAccess.Relationships = issueReader.ReadRelationships
		}
		if formatText {
			queueAccess.TextFormatting = issueReader.TextFormatting
		}
		if importedInspector {
			switch {
			case readNoteRevisions:
				queueAccess.ImportedConversation = func(ctx context.Context, tx pgx.Tx, actor, issue string) (issues.ImportedConversation, error) {
					return issueReader.ReadImportedConversationWithRevisionLinks(ctx, tx, actor, issue, changeNoteVisibility, deleteNotes)
				}
			case deleteNotes:
				queueAccess.ImportedConversation = func(ctx context.Context, tx pgx.Tx, actor, issue string) (issues.ImportedConversation, error) {
					return issueReader.ReadImportedConversationWithDeletion(ctx, tx, actor, issue, changeNoteVisibility)
				}
			case changeNoteVisibility:
				queueAccess.ImportedConversation = issueReader.ReadImportedConversationWithVisibility
			default:
				queueAccess.ImportedConversation = issueReader.ReadImportedConversation
			}
		}
		queue := queuestore.NewQueue(pool, queueAccess, provider)
		handler.AttachQueue(queue)
		if err := handler.AttachCompatibilityFilters(filterConfig, queuestore.FilterStore{Pool: pool, AuthorizeProject: queueAccess.Project}, queue); err != nil {
			log.Fatal("could not initialize compatibility filters")
		}
		if err := handler.AttachReporting(issues.NewReporting(app.ReportingProjects{Reader: reader}, reportstore.New(pool))); err != nil {
			log.Fatal("could not initialize report form")
		}
		if os.Getenv("MANTIS_PILOT_REPORT_CONTINUATION_REHEARSAL") == "1" {
			handler.AttachReportContinuation(identitypostgres.NewReportPreferences(pool, reader))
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

func workTriageReviews(ctx context.Context, runs *triage.Runs) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			jobContext, cancel := context.WithTimeout(ctx, 6*time.Second)
			_, err := runs.Work(jobContext)
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Print("triage review worker could not finish this poll")
			}
		}
	}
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
