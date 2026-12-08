package postgres

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

type tagPolicy struct {
	attach, detach, detachOwn, create, manage projects.Role
}

func defaultTagPolicy() tagPolicy {
	return tagPolicy{
		attach:    projects.Reporter,
		detach:    projects.Developer,
		detachOwn: projects.Reporter,
		create:    projects.Reporter,
		manage:    projects.Manager,
	}
}

func (r *IssueReader) readTagPolicy(ctx context.Context, tx pgx.Tx, projectID string) (tagPolicy, error) {
	p := defaultTagPolicy()
	err := tx.QueryRow(ctx, `SELECT attach_threshold, detach_threshold, detach_own_threshold, create_threshold, manage_threshold
		FROM issue_tag_policies WHERE project_id=$1::uuid`, projectID).Scan(
		&p.attach, &p.detach, &p.detachOwn, &p.create, &p.manage)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil
	}
	return p, err
}

func (r *IssueReader) ListAuthorizedTags(ctx context.Context, actor, query string) ([]issues.Tag, error) {
	return r.ListAuthorizedTagsFiltered(ctx, actor, query, false, 1)
}

func (r *IssueReader) ListAuthorizedTagsFiltered(ctx context.Context, actor, query string, unusedOnly bool, page int) ([]issues.Tag, error) {
	if actor == "" {
		return nil, issues.ErrTagForbidden
	}
	if page < 1 {
		page = 1
	}
	offset := (page - 1) * 20
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	if !r.actorHasTagViewRole(ctx, tx, actor) {
		return nil, issues.ErrTagForbidden
	}
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
	args = append(args, escaped, unusedOnly, offset)
	rows, err := tx.Query(ctx, cte+`
		SELECT t.id::text, t.name, t.description, t.created_by, t.created_at, t.retired_at,
			count(DISTINCT ai.id)::int AS usage_count
		FROM tag_definitions t
		LEFT JOIN issue_tag_associations a ON a.tag_id = t.id
		LEFT JOIN authorized_issues ai ON ai.id = a.issue_id
		WHERE t.retired_at IS NULL
		  AND ($4 = '' OR t.normalized_name LIKE $4 || '%' ESCAPE '\')
		GROUP BY t.id
		HAVING ($5 = false OR count(DISTINCT ai.id) = 0)
		ORDER BY t.normalized_name, t.id
		LIMIT 20 OFFSET $6`, args...)
	if err != nil {
		return nil, err
	}
	tags, err := pgx.CollectRows(rows, pgx.RowToStructByPos[issues.Tag])
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return tags, nil
}

func (r *IssueReader) ListIssueTags(ctx context.Context, actor, issueID string) ([]issues.IssueTag, error) {
	if actor == "" || !issues.ValidID(issueID) {
		return nil, issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return nil, err
	}
	var projectID string
	var role *projects.Role
	if err := tx.QueryRow(ctx, cte+` SELECT project_id::text, read_role FROM authorized_issues WHERE id=$4::uuid`, append(args, issueID)...).Scan(&projectID, &role); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, issues.ErrIssueUnavailable
		}
		return nil, err
	}
	pol, err := r.readTagPolicy(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT a.id::text, t.id::text, t.name, a.attached_by, a.attached_at, t.created_by
		FROM issue_tag_associations a
		JOIN tag_definitions t ON t.id = a.tag_id
		WHERE a.issue_id=$1::uuid AND t.retired_at IS NULL
		ORDER BY t.normalized_name, a.id`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []issues.IssueTag
	for rows.Next() {
		var item issues.IssueTag
		var tagCreatedBy string
		if err := rows.Scan(&item.AssociationID, &item.TagID, &item.Name, &item.AttachedBy, &item.AttachedAt, &tagCreatedBy); err != nil {
			return nil, err
		}
		if role != nil {
			item.CanDetach = *role >= pol.detach || ((item.AttachedBy == actor || tagCreatedBy == actor) && *role >= pol.detachOwn)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (r *IssueReader) CreateTag(ctx context.Context, actor, name, description string) (issues.Tag, error) {
	if actor == "" {
		return issues.Tag{}, issues.ErrTagForbidden
	}
	clean, norm, err := issues.NormalizeTagName(name)
	if err != nil {
		return issues.Tag{}, err
	}
	cleanDesc := strings.TrimSpace(description)
	if !utf8.ValidString(cleanDesc) || len(cleanDesc) > 65535 || strings.ContainsRune(cleanDesc, 0) {
		return issues.Tag{}, issues.ErrInvalidTagName
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.Tag{}, err
	}
	defer rollbackNoteTransaction(tx)
	if !r.actorHasTagCreatorRole(ctx, tx, actor) {
		return issues.Tag{}, issues.ErrTagForbidden
	}
	var tag issues.Tag
	err = tx.QueryRow(ctx, `INSERT INTO tag_definitions (name, normalized_name, description, created_by)
		VALUES ($1, $2, $3, $4)
		RETURNING id::text, name, description, created_by, created_at, retired_at, 0`,
		clean, norm, cleanDesc, actor).Scan(
		&tag.ID, &tag.Name, &tag.Description, &tag.CreatedBy, &tag.CreatedAt, &tag.RetiredAt, &tag.UsageCount)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return issues.Tag{}, issues.ErrTagDuplicate
		}
		return issues.Tag{}, err
	}
	return tag, tx.Commit(ctx)
}

func (r *IssueReader) UpdateTag(ctx context.Context, actor, tagID, name, description string) (issues.Tag, error) {
	if actor == "" || !issues.ValidID(tagID) {
		return issues.Tag{}, issues.ErrTagNotFound
	}
	clean, norm, err := issues.NormalizeTagName(name)
	if err != nil {
		return issues.Tag{}, err
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.Tag{}, err
	}
	defer rollbackNoteTransaction(tx)
	var createdBy, oldName, oldNorm, oldDesc string
	var retired bool
	if err := tx.QueryRow(ctx, `SELECT created_by, name, normalized_name, description, retired_at IS NOT NULL FROM tag_definitions WHERE id=$1::uuid FOR UPDATE`, tagID).Scan(&createdBy, &oldName, &oldNorm, &oldDesc, &retired); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return issues.Tag{}, issues.ErrTagNotFound
		}
		return issues.Tag{}, err
	}
	if retired {
		return issues.Tag{}, issues.ErrTagRetired
	}
	if createdBy != actor && !r.actorHasAnyManagerRole(ctx, tx, actor) {
		return issues.Tag{}, issues.ErrTagForbidden
	}
	cleanDesc := strings.TrimSpace(description)
	if !utf8.ValidString(cleanDesc) || len(cleanDesc) > 65535 || strings.ContainsRune(cleanDesc, 0) {
		return issues.Tag{}, issues.ErrInvalidTagName
	}
	if clean == oldName && cleanDesc == oldDesc {
		var tag issues.Tag
		if err := tx.QueryRow(ctx, `SELECT id::text, name, description, created_by, created_at, retired_at, 0 FROM tag_definitions WHERE id=$1::uuid`, tagID).Scan(
			&tag.ID, &tag.Name, &tag.Description, &tag.CreatedBy, &tag.CreatedAt, &tag.RetiredAt, &tag.UsageCount); err != nil {
			return issues.Tag{}, err
		}
		return tag, tx.Commit(ctx)
	}
	var tag issues.Tag
	err = tx.QueryRow(ctx, `UPDATE tag_definitions SET name=$2, normalized_name=$3, description=$4
		WHERE id=$1::uuid
		RETURNING id::text, name, description, created_by, created_at, retired_at, 0`,
		tagID, clean, norm, cleanDesc).Scan(
		&tag.ID, &tag.Name, &tag.Description, &tag.CreatedBy, &tag.CreatedAt, &tag.RetiredAt, &tag.UsageCount)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return issues.Tag{}, issues.ErrTagDuplicate
		}
		return issues.Tag{}, err
	}
	if norm != oldNorm {
		if _, err := tx.Exec(ctx, `SELECT id FROM issue_tag_associations WHERE tag_id=$1::uuid FOR UPDATE`, tagID); err != nil {
			return issues.Tag{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_history (issue_id, actor_id, event_type)
			SELECT issue_id, $2, 'tag_renamed' FROM issue_tag_associations WHERE tag_id=$1::uuid`, tagID, actor); err != nil {
			return issues.Tag{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_tag_events (issue_id, tag_id, actor_id, event_type, previous_name, new_name)
			SELECT issue_id, $1::uuid, $2, 'tag_renamed', $3, $4 FROM issue_tag_associations WHERE tag_id=$1::uuid`, tagID, actor, oldName, clean); err != nil {
			return issues.Tag{}, err
		}
	}
	return tag, tx.Commit(ctx)
}

func (r *IssueReader) RetireTag(ctx context.Context, actor, tagID string) error {
	if actor == "" || !issues.ValidID(tagID) {
		return issues.ErrTagNotFound
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackNoteTransaction(tx)
	var createdBy string
	var retired bool
	if err := tx.QueryRow(ctx, `SELECT created_by, retired_at IS NOT NULL FROM tag_definitions WHERE id=$1::uuid FOR UPDATE`, tagID).Scan(&createdBy, &retired); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return issues.ErrTagNotFound
		}
		return err
	}
	if retired {
		return issues.ErrTagRetired
	}
	if createdBy != actor && !r.actorHasAnyManagerRole(ctx, tx, actor) {
		return issues.ErrTagForbidden
	}
	// Lock affected associations before authorization check and deletion.
	if _, err := tx.Exec(ctx, `SELECT id FROM issue_tag_associations WHERE tag_id=$1::uuid FOR UPDATE`, tagID); err != nil {
		return err
	}
	// Recheck every linked issue is readable, writable, and detachable by actor before retiring any link.
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return err
	}
	var unauthorized int
	if err := tx.QueryRow(ctx, cte+` SELECT count(*) FROM issue_tag_associations a
		LEFT JOIN authorized_issues ai ON ai.id=a.issue_id
		LEFT JOIN issue_tag_policies p ON p.project_id=ai.project_id
		WHERE a.tag_id=$4::uuid AND (
			ai.id IS NULL OR ai.status = 'closed' OR ai.read_role IS NULL OR (
				ai.read_role < coalesce(p.detach_threshold, 55)
				AND NOT ((a.attached_by=$1 OR $5=$1) AND ai.read_role >= coalesce(p.detach_own_threshold, 25))
			)
		)`, append(args, tagID, createdBy)...).Scan(&unauthorized); err != nil {
		return err
	}
	if unauthorized > 0 {
		return issues.ErrTagForbidden
	}
	if _, err := tx.Exec(ctx, `UPDATE issues SET updated_at=current_timestamp, write_revision=write_revision+1
		WHERE id IN (SELECT issue_id FROM issue_tag_associations WHERE tag_id=$1::uuid)`, tagID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_history (issue_id, actor_id, event_type)
		SELECT issue_id, $2, 'tag_detached' FROM issue_tag_associations WHERE tag_id=$1::uuid`, tagID, actor); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM issue_tag_associations WHERE tag_id=$1::uuid`, tagID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE tag_definitions SET retired_at=current_timestamp, retired_by=$2 WHERE id=$1::uuid`, tagID, actor); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *IssueReader) AttachIssueTags(ctx context.Context, actor, issueID string, names []string) ([]issues.IssueTag, error) {
	if actor == "" || !issues.ValidID(issueID) {
		return nil, issues.ErrIssueUnavailable
	}
	if len(names) > 256 {
		return nil, issues.ErrInvalidTagName
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, err
	}
	defer rollbackNoteTransaction(tx)
	state, err := r.lockIssueWrite(ctx, tx, actor, issueID, "")
	if err != nil {
		return nil, err
	}
	pol, err := r.readTagPolicy(ctx, tx, state.projectID)
	if err != nil {
		return nil, err
	}
	if state.status == "closed" || state.role == nil || *state.role < pol.attach {
		return nil, issues.ErrTagForbidden
	}
	var added int64
	for _, raw := range names {
		tagID, _, err := r.resolveTagInputTx(ctx, tx, actor, raw, *state.role >= pol.create)
		if err != nil {
			return nil, err
		}
		ct, err := tx.Exec(ctx, `INSERT INTO issue_tag_associations (issue_id, tag_id, attached_by) VALUES ($1::uuid, $2::uuid, $3)
			ON CONFLICT (issue_id, tag_id) DO NOTHING`, issueID, tagID, actor)
		if err != nil {
			return nil, err
		}
		added += ct.RowsAffected()
	}
	if added > 0 {
		if _, err := tx.Exec(ctx, `UPDATE issues SET updated_at=current_timestamp, write_revision=write_revision+1 WHERE id=$1::uuid`, issueID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1::uuid, $2, 'tag_attached')`, issueID, actor); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return r.ListIssueTags(ctx, actor, issueID)
}

func (r *IssueReader) DetachIssueTag(ctx context.Context, actor, issueID, tagID string) error {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(tagID) {
		return issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackNoteTransaction(tx)
	state, err := r.lockIssueWrite(ctx, tx, actor, issueID, "")
	if err != nil {
		return err
	}
	pol, err := r.readTagPolicy(ctx, tx, state.projectID)
	if err != nil {
		return err
	}
	if state.status == "closed" || state.role == nil {
		return issues.ErrTagForbidden
	}
	var attachedBy, tagCreatedBy string
	err = tx.QueryRow(ctx, `SELECT a.attached_by, d.created_by FROM issue_tag_associations a
		JOIN tag_definitions d ON d.id=a.tag_id
		WHERE a.issue_id=$1::uuid AND a.tag_id=$2::uuid FOR UPDATE OF a`, issueID, tagID).Scan(&attachedBy, &tagCreatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		if *state.role < pol.detach && *state.role < pol.detachOwn {
			return issues.ErrTagForbidden
		}
		return tx.Commit(ctx)
	}
	if err != nil {
		return err
	}
	if *state.role < pol.detach && !((attachedBy == actor || tagCreatedBy == actor) && *state.role >= pol.detachOwn) {
		return issues.ErrTagForbidden
	}
	if _, err := tx.Exec(ctx, `DELETE FROM issue_tag_associations WHERE issue_id=$1::uuid AND tag_id=$2::uuid`, issueID, tagID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE issues SET updated_at=current_timestamp, write_revision=write_revision+1 WHERE id=$1::uuid`, issueID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1::uuid, $2, 'tag_detached')`, issueID, actor); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *IssueReader) ReconcileIssueTags(ctx context.Context, actor, issueID string, names []string) ([]issues.IssueTag, error) {
	if actor == "" || !issues.ValidID(issueID) {
		return nil, issues.ErrIssueUnavailable
	}
	if len(names) > 256 {
		return nil, issues.ErrInvalidTagName
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, err
	}
	defer rollbackNoteTransaction(tx)
	state, err := r.lockIssueWrite(ctx, tx, actor, issueID, "")
	if err != nil {
		return nil, err
	}
	pol, err := r.readTagPolicy(ctx, tx, state.projectID)
	if err != nil {
		return nil, err
	}
	desired := make(map[string]string, len(names))
	for _, raw := range names {
		if state.role == nil || *state.role < pol.attach {
			return nil, issues.ErrTagForbidden
		}
		tagID, tagName, err := r.resolveTagInputTx(ctx, tx, actor, raw, *state.role >= pol.create)
		if err != nil {
			return nil, err
		}
		desired[tagID] = tagName
	}
	rows, err := tx.Query(ctx, `SELECT a.tag_id::text, a.attached_by, d.created_by FROM issue_tag_associations a
		JOIN tag_definitions d ON d.id=a.tag_id
		WHERE a.issue_id=$1::uuid FOR UPDATE OF a`, issueID)
	if err != nil {
		return nil, err
	}
	type assocOwner struct{ attachedBy, createdBy string }
	existing := make(map[string]assocOwner)
	for rows.Next() {
		var tid, att, cb string
		if err := rows.Scan(&tid, &att, &cb); err != nil {
			rows.Close()
			return nil, err
		}
		existing[tid] = assocOwner{attachedBy: att, createdBy: cb}
	}
	rows.Close()
	changed := false
	for tid, owner := range existing {
		if _, keep := desired[tid]; !keep {
			if state.role == nil || (*state.role < pol.detach && !((owner.attachedBy == actor || owner.createdBy == actor) && *state.role >= pol.detachOwn)) {
				return nil, issues.ErrTagForbidden
			}
			if _, err := tx.Exec(ctx, `DELETE FROM issue_tag_associations WHERE issue_id=$1::uuid AND tag_id=$2::uuid`, issueID, tid); err != nil {
				return nil, err
			}
			changed = true
		}
	}
	for tid := range desired {
		if _, present := existing[tid]; !present {
			if state.role == nil || *state.role < pol.attach {
				return nil, issues.ErrTagForbidden
			}
			if _, err := tx.Exec(ctx, `INSERT INTO issue_tag_associations (issue_id, tag_id, attached_by) VALUES ($1::uuid, $2::uuid, $3)`, issueID, tid, actor); err != nil {
				return nil, err
			}
			changed = true
		}
	}
	if state.status == "closed" {
		return nil, issues.ErrTagForbidden
	}
	if changed {
		if _, err := tx.Exec(ctx, `UPDATE issues SET updated_at=current_timestamp, write_revision=write_revision+1 WHERE id=$1::uuid`, issueID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1::uuid, $2, 'tags_reconciled')`, issueID, actor); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return r.ListIssueTags(ctx, actor, issueID)
}

func (r *IssueReader) resolveTagInputTx(ctx context.Context, tx pgx.Tx, actor, raw string, canCreate bool) (string, string, error) {
	trimmed := strings.TrimSpace(raw)
	if issues.ValidID(trimmed) {
		var tagID, tagName string
		var retired bool
		err := tx.QueryRow(ctx, `SELECT id::text, name, retired_at IS NOT NULL FROM tag_definitions WHERE id=$1::uuid FOR SHARE`, trimmed).Scan(&tagID, &tagName, &retired)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", "", issues.ErrTagNotFound
			}
			return "", "", err
		}
		if retired {
			return "", "", issues.ErrTagRetired
		}
		return tagID, tagName, nil
	}
	clean, norm, err := issues.NormalizeTagName(raw)
	if err != nil {
		return "", "", err
	}
	tagID, err := r.resolveOrCreateTagTx(ctx, tx, actor, clean, norm, canCreate)
	if err != nil {
		return "", "", err
	}
	return tagID, clean, nil
}

func (r *IssueReader) resolveOrCreateTagTx(ctx context.Context, tx pgx.Tx, actor, clean, norm string, canCreate bool) (string, error) {
	var tagID string
	var retired bool
	err := tx.QueryRow(ctx, `SELECT id::text, retired_at IS NOT NULL FROM tag_definitions WHERE normalized_name=$1 FOR SHARE`, norm).Scan(&tagID, &retired)
	if errors.Is(err, pgx.ErrNoRows) {
		if !canCreate {
			return "", issues.ErrTagForbidden
		}
		_, _ = tx.Exec(ctx, `SAVEPOINT sp_tag_create`)
		err = tx.QueryRow(ctx, `INSERT INTO tag_definitions (name, normalized_name, created_by) VALUES ($1, $2, $3) RETURNING id::text`,
			clean, norm, actor).Scan(&tagID)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				_, _ = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT sp_tag_create`)
				if err2 := tx.QueryRow(ctx, `SELECT id::text, retired_at IS NOT NULL FROM tag_definitions WHERE normalized_name=$1`, norm).Scan(&tagID, &retired); err2 != nil {
					return "", err2
				}
				if retired {
					return "", issues.ErrTagRetired
				}
				return tagID, nil
			}
			return "", err
		}
		_, _ = tx.Exec(ctx, `RELEASE SAVEPOINT sp_tag_create`)
		return tagID, nil
	}
	if err != nil {
		return "", err
	}
	if retired {
		return "", issues.ErrTagRetired
	}
	return tagID, nil
}

func (r *IssueReader) actorHasTagViewRole(ctx context.Context, tx pgx.Tx, actor string) bool {
	var ok bool
	_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_members WHERE actor_id=$1 AND role_level>=10)
		OR EXISTS (SELECT 1 FROM project_actor_roles WHERE actor_id=$1 AND role_level>=10)`, actor).Scan(&ok)
	return ok
}

func (r *IssueReader) actorHasTagCreatorRole(ctx context.Context, tx pgx.Tx, actor string) bool {
	var ok bool
	_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_members WHERE actor_id=$1 AND role_level>=25)
		OR EXISTS (SELECT 1 FROM project_actor_roles WHERE actor_id=$1 AND role_level>=25)`, actor).Scan(&ok)
	return ok
}

func (r *IssueReader) actorHasAnyManagerRole(ctx context.Context, tx pgx.Tx, actor string) bool {
	var ok bool
	_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_members WHERE actor_id=$1 AND role_level>=70)
		OR EXISTS (SELECT 1 FROM project_actor_roles WHERE actor_id=$1 AND role_level>=70)`, actor).Scan(&ok)
	return ok
}
