package postgres

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/migrations"
)

const (
	attachmentProject    = "94600000-0000-4000-8000-000000000001"
	attachmentIssue      = "94600000-0000-4000-8000-000000000002"
	otherAttachmentIssue = "94600000-0000-4000-8000-000000000003"
	attachmentNote       = "94600000-0000-4000-8000-000000000004"
	issueAttachment      = "94600000-0000-4000-8000-000000000005"
	noteAttachment       = "94600000-0000-4000-8000-000000000006"
)

func attachmentTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("requires MANTIS_PILOT_PG_DSN")
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) })
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	schema := "attachment_test_" + hex.EncodeToString(nonce[:])
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if _, err := admin.Exec(ctx, "SET search_path TO "+quoted); err != nil {
		t.Fatal(err)
	}
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range packaged.Steps {
		if _, err := admin.Exec(ctx, step.SQL); err != nil {
			t.Fatalf("apply fixture migration %s: %v", step.Name, err)
		}
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema
	config.MaxConns = 3
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	attachmentExec(t, pool, `INSERT INTO projects(id,name,enabled,is_public) VALUES ($1,'Attachments',true,true)`, attachmentProject)
	for _, owner := range []string{attachmentIssue, otherAttachmentIssue} {
		attachmentExec(t, pool, `INSERT INTO issues(id,project_id,category_id,reporter_id,summary,description,steps,additional_information,status,resolution,visibility)
			VALUES ($1,$2,$2,'author','File fixture','','','','new','open','public')`, owner, attachmentProject)
	}
	attachmentExec(t, pool, `INSERT INTO issue_notes(id,issue_id,author_id,note,visibility) VALUES ($1,$2,'author','A public note','public')`, attachmentNote, attachmentIssue)
	return pool
}

func attachmentExec(t *testing.T, pool *pgxpool.Pool, statement string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

const insertAttachmentFixture = `INSERT INTO issue_attachments (id,issue_id,note_id,uploader_id,filename,media_type,byte_count,bytes)
	VALUES ($1,$2,$3,'author','fixture.txt','text/plain',octet_length($4::bytea),$4)`

// TestCase 91a77144-74d5-475e-8ed7-82630f93c60f, Epic 946 S2.
func TestAttachmentContentPostgresParentIntegrity(t *testing.T) {
	pool := attachmentTestPool(t)
	payload := []byte{0, 3, 0xff}
	attachmentExec(t, pool, insertAttachmentFixture, issueAttachment, attachmentIssue, nil, payload)
	attachmentExec(t, pool, insertAttachmentFixture, noteAttachment, attachmentIssue, attachmentNote, payload)

	_, err := pool.Exec(t.Context(), insertAttachmentFixture, "94600000-0000-4000-8000-000000000010", otherAttachmentIssue, attachmentNote, payload)
	assertAttachmentForeignKey(t, "cross-issue note", err)
	_, err = pool.Exec(t.Context(), `DELETE FROM issue_notes WHERE id=$1`, attachmentNote)
	assertAttachmentForeignKey(t, "implicit parent removal", err)

	var issueOnly, noteOwned bool
	if err := pool.QueryRow(t.Context(), `SELECT (SELECT note_id IS NULL FROM issue_attachments WHERE id=$1),
		(SELECT note_id=$3 FROM issue_attachments WHERE id=$2)`, issueAttachment, noteAttachment, attachmentNote).Scan(&issueOnly, &noteOwned); err != nil {
		t.Fatal(err)
	}
	if !issueOnly || !noteOwned {
		t.Fatal("foreign-key refusal changed either valid attachment association")
	}

	t.Run("committed note visibility change", func(t *testing.T) {
		policies := projectpostgres.New(pool)
		regular := NewIssueReader(pool, policies, nil)
		assertDownload := func(attachment issues.AttachmentContent, err error) {
			t.Helper()
			if err != nil || !bytes.Equal(attachment.Bytes, payload) ||
				attachment.Filename != "fixture.txt" || attachment.MediaType != "text/plain" {
				t.Fatalf("want authorized attachment bytes and metadata, got %+v, %v", attachment, err)
			}
		}
		assertDownload(regular.ReadAttachment(t.Context(), "peer", attachmentIssue, issueAttachment))
		assertDownload(regular.ReadAttachment(t.Context(), "peer", attachmentIssue, noteAttachment))

		snapshot := NewIssueReader(pool, attachmentSnapshotPolicies{policies, func() {
			// The reader holds its first transaction open. Commit through a
			// separate pooled connection before it reads metadata or payload.
			attachmentExec(t, pool, `UPDATE issue_notes SET visibility='private' WHERE id=$1`, attachmentNote)
		}}, nil)
		assertDownload(snapshot.ReadAttachment(t.Context(), "peer", attachmentIssue, noteAttachment))

		attachment, err := regular.ReadAttachment(t.Context(), "peer", attachmentIssue, noteAttachment)
		if !errors.Is(err, issues.ErrAttachmentUnavailable) || attachment.Filename != "" ||
			attachment.MediaType != "" || attachment.Bytes != nil {
			t.Fatalf("fresh snapshot must withhold the private attachment, got %+v, %v", attachment, err)
		}
		assertDownload(regular.ReadAttachment(t.Context(), "peer", attachmentIssue, issueAttachment))
		assertDownload(regular.ReadAttachment(t.Context(), "author", attachmentIssue, noteAttachment))
	})
}

type attachmentSnapshotPolicies struct {
	projects.IssueReadPolicies
	afterRead func()
}

func (p attachmentSnapshotPolicies) ReadAccess(ctx context.Context, query projects.Query, actor, projectID string) ([]projects.IssueReadAccess, error) {
	access, err := p.IssueReadPolicies.ReadAccess(ctx, query, actor, projectID)
	if err == nil {
		p.afterRead()
	}
	return access, err
}

func assertAttachmentForeignKey(t *testing.T, operation string, err error) {
	t.Helper()
	var postgresErr *pgconn.PgError
	if !errors.As(err, &postgresErr) || postgresErr.Code != "23503" {
		t.Fatalf("%s: expected foreign-key refusal, got %v", operation, err)
	}
}
