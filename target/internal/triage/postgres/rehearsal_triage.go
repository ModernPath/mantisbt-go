package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/triage"
)

const (
	triageSummaryRunes          = 200
	triageDescriptionRunes      = 1000
	triageSummaryInputBytes     = 4 * 1024
	triageDescriptionInputBytes = 32 * 1024
	triageCandidatePool         = 100
	triageDistinctTerms         = 64
)

type IssueAuthorizer interface {
	AuthorizedIssues(context.Context, pgx.Tx, string, string, issues.ReadMode) (string, []any, error)
}

type Catalogue struct {
	pool       *pgxpool.Pool
	authorizer IssueAuthorizer
}

func NewCatalogue(pool *pgxpool.Pool, authorizer IssueAuthorizer) *Catalogue {
	return &Catalogue{pool: pool, authorizer: authorizer}
}

var _ triage.Catalogue = (*Catalogue)(nil)

// Read captures the visible source and a small set of relevant issues from its owning project.
func (r *Catalogue) Read(ctx context.Context, actor, sourceID string) (triage.Snapshot, error) {
	if actor == "" || !issues.ValidID(sourceID) {
		return triage.Snapshot{}, triage.ErrUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return triage.Snapshot{}, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.authorizer.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return triage.Snapshot{}, err
	}
	source, err := readTriageSource(ctx, tx, cte, args, sourceID)
	if err != nil {
		return triage.Snapshot{}, err
	}

	rows, err := tx.Query(ctx, cte+`
		SELECT candidate.id::text, left(candidate.summary,$4), left(candidate.description,$5)
		FROM authorized_issues candidate
		WHERE candidate.project_id=$7::uuid AND candidate.id<>$6::uuid
		ORDER BY candidate.updated_at DESC, candidate.id
		LIMIT $8`, append(args, triageSummaryRunes, triageDescriptionRunes, sourceID, source.Ref.ProjectID, triageCandidatePool)...)
	if err != nil {
		return triage.Snapshot{}, err
	}
	pool, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (triage.Evidence, error) {
		var candidate triage.Evidence
		err := row.Scan(&candidate.Ref.ID, &candidate.Summary, &candidate.Description)
		return candidate, err
	})
	if err != nil {
		return triage.Snapshot{}, err
	}
	ids := rankTriageCandidates(source, pool)
	candidates, err := readTriageCandidates(ctx, tx, cte, args, source.Ref, ids)
	if err != nil {
		return triage.Snapshot{}, err
	}
	if len(ids) != len(candidates) {
		return triage.Snapshot{}, triage.ErrUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return triage.Snapshot{}, err
	}
	return triage.Snapshot{Source: source, Candidates: candidates}, nil
}

// Current verifies the source role and the requested evidence in one fresh snapshot.
func (r *Catalogue) Current(ctx context.Context, actor string, source triage.IssueRef, selected []triage.IssueRef) (bool, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	valid, err := r.CurrentIn(ctx, tx, actor, source, selected)
	if err != nil || !valid {
		return valid, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// CurrentIn rechecks exact revisions within the caller's ordinary issue write transaction.
// The approval command invokes it after both issue locks have been acquired.
func (r *Catalogue) CurrentIn(ctx context.Context, tx pgx.Tx, actor string, source triage.IssueRef, selected []triage.IssueRef) (bool, error) {
	if actor == "" || !validTriageRef(source) || len(selected) > triage.MaxCandidates {
		return false, nil
	}
	ids := make([]string, 0, len(selected))
	seen := map[string]bool{source.ID: true}
	for _, candidate := range selected {
		if !validTriageRef(candidate) || candidate.ProjectID != source.ProjectID || seen[candidate.ID] {
			return false, nil
		}
		ids = append(ids, candidate.ID)
		seen[candidate.ID] = true
	}
	cte, args, err := r.authorizer.AuthorizedIssues(ctx, tx, actor, source.ProjectID, issues.ReadDetail)
	if err != nil {
		return false, err
	}
	current, err := readTriageSource(ctx, tx, cte, args, source.ID)
	if errors.Is(err, triage.ErrUnavailable) {
		return false, nil
	}
	if err != nil || current.Ref != source {
		return false, err
	}
	candidates, err := readTriageCandidates(ctx, tx, cte, args, current.Ref, ids)
	if err != nil || len(candidates) != len(selected) {
		return false, err
	}
	for i, candidate := range candidates {
		if candidate.Ref != selected[i] {
			return false, nil
		}
	}
	return true, nil
}

// PairReadableIn checks current read scope for an already-decided receipt.
// An approved action can itself advance both issue revisions.
func (r *Catalogue) PairReadableIn(ctx context.Context, tx pgx.Tx, actor, projectID, sourceID, originalID string) (bool, error) {
	if actor == "" || !issues.ValidID(projectID) || !issues.ValidID(sourceID) || !issues.ValidID(originalID) || sourceID == originalID {
		return false, nil
	}
	cte, args, err := r.authorizer.AuthorizedIssues(ctx, tx, actor, projectID, issues.ReadDetail)
	if err != nil {
		return false, err
	}
	var readable bool
	err = tx.QueryRow(ctx, cte+`SELECT count(*)=2 FROM authorized_issues
		WHERE project_id=$2::uuid AND id IN ($4::uuid,$5::uuid)`, append(args, sourceID, originalID)...).Scan(&readable)
	return readable, err
}

func validTriageRef(ref triage.IssueRef) bool {
	return issues.ValidID(ref.ID) && issues.ValidID(ref.ProjectID) && len(ref.Revision) == sha256.Size*2
}

// The evidence sanitizer needs complete fields to recognize markup near its output cap.
// Fetch whole fields within a processing budget and omit larger fields. Full field digests
// still detect edits to omitted text and text past the model's outbound limit.
const triageEvidenceFields = `i.id::text, i.project_id::text,
	CASE WHEN octet_length(i.summary)<=$4 THEN i.summary ELSE '' END,
	CASE WHEN octet_length(i.description)<=$5 THEN i.description ELSE '' END,
	i.updated_at, i.visibility, i.status, sha256(convert_to(i.summary,'UTF8')), sha256(convert_to(i.description,'UTF8'))`

func readTriageSource(ctx context.Context, tx pgx.Tx, cte string, args []any, sourceID string) (triage.Evidence, error) {
	source, err := scanTriageEvidence(tx.QueryRow(ctx, cte+`
		SELECT `+triageEvidenceFields+`
		FROM authorized_issues i
		WHERE i.id=$6::uuid AND i.read_role IN ($7,$8)`, append(args, triageSummaryInputBytes, triageDescriptionInputBytes,
		sourceID, projects.Developer, projects.Manager)...))
	if errors.Is(err, pgx.ErrNoRows) {
		return triage.Evidence{}, triage.ErrUnavailable
	}
	return source, err
}

func readTriageCandidates(ctx context.Context, tx pgx.Tx, cte string, args []any, source triage.IssueRef, ids []string) ([]triage.Evidence, error) {
	if len(ids) == 0 {
		return []triage.Evidence{}, nil
	}
	rows, err := tx.Query(ctx, cte+`
		SELECT `+triageEvidenceFields+`
		FROM unnest($8::text[]) WITH ORDINALITY AS selected(id,position)
		JOIN authorized_issues i ON i.id=selected.id::uuid
		WHERE i.id<>$6::uuid AND i.project_id=$7::uuid
		ORDER BY selected.position`, append(args, triageSummaryInputBytes, triageDescriptionInputBytes, source.ID, source.ProjectID, ids)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (triage.Evidence, error) { return scanTriageEvidence(row) })
}

func scanTriageEvidence(row interface{ Scan(...any) error }) (triage.Evidence, error) {
	var evidence triage.Evidence
	var updated time.Time
	var visibility, status string
	var summaryDigest, descriptionDigest []byte
	if err := row.Scan(&evidence.Ref.ID, &evidence.Ref.ProjectID, &evidence.Summary, &evidence.Description,
		&updated, &visibility, &status, &summaryDigest, &descriptionDigest); err != nil {
		return triage.Evidence{}, err
	}
	// Use structured fields to keep different issue and content boundaries distinct in the digest.
	encoded, err := json.Marshal([]any{evidence.Ref.ID, evidence.Ref.ProjectID, updated.UTC(), visibility, status, summaryDigest, descriptionDigest})
	if err != nil {
		return triage.Evidence{}, err
	}
	revision := sha256.Sum256(encoded)
	evidence.Ref.Revision = hex.EncodeToString(revision[:])
	return evidence, nil
}

// A higher number of shared distinct terms ranks first. Equal scores retain the database's
// recency and ID order. Issues with no overlapping terms never enter the evidence packet.
func rankTriageCandidates(source triage.Evidence, candidates []triage.Evidence) []string {
	sourceTerms := triageTerms(source.Summary, source.Description)
	type match struct {
		id    string
		score int
	}
	matches := make([]match, 0, len(candidates))
	for _, candidate := range candidates {
		score := 0
		for term := range triageTerms(candidate.Summary, candidate.Description) {
			if sourceTerms[term] {
				score++
			}
		}
		if score > 0 {
			matches = append(matches, match{id: candidate.Ref.ID, score: score})
		}
	}
	slices.SortStableFunc(matches, func(left, right match) int { return right.score - left.score })
	limit := min(len(matches), triage.MaxCandidates)
	ids := make([]string, 0, limit)
	for _, candidate := range matches[:limit] {
		ids = append(ids, candidate.id)
	}
	return ids
}

func triageTerms(summary, description string) map[string]bool {
	terms := make(map[string]bool)
	for _, term := range strings.FieldsFunc(strings.ToLower(summary+" "+description), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}) {
		if utf8.RuneCountInString(term) >= 3 {
			terms[term] = true
		}
		if len(terms) == triageDistinctTerms {
			break
		}
	}
	return terms
}
