package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

type monitorPolicy struct {
	monitor, manage, add, remove, list projects.Role
}

func (r *IssueReader) readMonitorPolicy(ctx context.Context, tx pgx.Tx, projectID string) (monitorPolicy, error) {
	p := monitorPolicy{
		monitor: projects.Reporter,
		manage:  projects.Developer,
		add:     projects.Developer,
		remove:  projects.Developer,
		list:    projects.Developer,
	}
	err := tx.QueryRow(ctx, `SELECT monitor_threshold, manage_monitors_threshold, add_monitors_threshold, remove_monitors_threshold, list_monitors_threshold
		FROM issue_monitor_policies WHERE project_id=$1::uuid`, projectID).Scan(&p.monitor, &p.manage, &p.add, &p.remove, &p.list)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil
	}
	return p, err
}

func (r *IssueReader) StartMonitoring(ctx context.Context, actor, targetActor, issueID string) error {
	if actor == "" || targetActor == "" || !issues.ValidID(issueID) {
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
	pol, err := r.readMonitorPolicy(ctx, tx, state.projectID)
	if err != nil {
		return err
	}
	if state.role == nil || (actor == targetActor && *state.role < pol.monitor) || (actor != targetActor && *state.role < pol.add) {
		return issues.ErrMonitorForbidden
	}
	if _, ok := r.profiles.Username(targetActor); !ok {
		return issues.ErrMonitorForbidden
	}
	// Verify target can read the issue before adding.
	cte, args, err := r.AuthorizedIssues(ctx, tx, targetActor, "", issues.ReadDetail)
	if err != nil {
		return err
	}
	var targetRole *projects.Role
	if err := tx.QueryRow(ctx, cte+` SELECT read_role FROM authorized_issues WHERE id=$4::uuid`, append(args, issueID)...).Scan(&targetRole); err != nil {
		return issues.ErrMonitorForbidden
	}
	if targetRole == nil || *targetRole < pol.monitor {
		return issues.ErrMonitorForbidden
	}
	tag, err := tx.Exec(ctx, `INSERT INTO issue_monitors (issue_id, actor_id) VALUES ($1::uuid, $2) ON CONFLICT DO NOTHING`, issueID, targetActor)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1::uuid, $2, 'monitor_added')`, issueID, actor); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_monitor_events (issue_id, actor_id, target_actor_id, action) VALUES ($1::uuid, $2, $3, 'added')`, issueID, actor, targetActor); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (r *IssueReader) StopMonitoring(ctx context.Context, actor, targetActor, issueID string) error {
	if actor == "" || targetActor == "" || !issues.ValidID(issueID) {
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
	pol, err := r.readMonitorPolicy(ctx, tx, state.projectID)
	if err != nil {
		return err
	}
	if state.role == nil || (actor == targetActor && *state.role < pol.monitor) || (actor != targetActor && *state.role < pol.remove) {
		return issues.ErrMonitorForbidden
	}
	tag, err := tx.Exec(ctx, `DELETE FROM issue_monitors WHERE issue_id=$1::uuid AND actor_id=$2`, issueID, targetActor)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1::uuid, $2, 'monitor_removed')`, issueID, actor); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_monitor_events (issue_id, actor_id, target_actor_id, action) VALUES ($1::uuid, $2, $3, 'removed')`, issueID, actor, targetActor); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (r *IssueReader) ListMonitors(ctx context.Context, actor, issueID string) ([]issues.IssueMonitor, error) {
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
	pol, err := r.readMonitorPolicy(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	canListAll := role != nil && *role >= pol.list
	rows, err := tx.Query(ctx, `SELECT actor_id FROM issue_monitors WHERE issue_id=$1::uuid ORDER BY actor_id`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []issues.IssueMonitor{}
	for rows.Next() {
		var mActor string
		if err := rows.Scan(&mActor); err != nil {
			return nil, err
		}
		if !canListAll && mActor != actor {
			continue
		}
		uname, _ := r.profiles.Username(mActor)
		out = append(out, issues.IssueMonitor{ActorID: mActor, Username: uname})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (r *IssueReader) RecordIssueMentions(ctx context.Context, actor, issueID string, noteID *string, candidates []string, resolveActor func(username string) (string, bool)) error {
	if actor == "" || !issues.ValidID(issueID) {
		return issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackNoteTransaction(tx)
	if _, err := r.lockIssueWrite(ctx, tx, actor, issueID, ""); err != nil {
		return err
	}
	noteVis := "public"
	if noteID != nil {
		if err := tx.QueryRow(ctx, `SELECT visibility FROM issue_notes WHERE id=$1::uuid AND issue_id=$2::uuid AND retired_at IS NULL`, *noteID, issueID).Scan(&noteVis); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return issues.ErrIssueUnavailable
			}
			return err
		}
	}
	if err := r.RecordIssueMentionsTx(ctx, tx, actor, issueID, noteID, noteVis, candidates, resolveActor); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *IssueReader) RecordIssueMentionsTx(ctx context.Context, tx pgx.Tx, actor, issueID string, noteID *string, noteVisibility string, candidates []string, resolveActor func(username string) (string, bool)) error {
	kind := "issue"
	if noteID != nil {
		kind = "note"
	}
	seen := map[string]struct{}{}
	for _, uname := range candidates {
		targetID, ok := resolveActor(uname)
		if !ok || targetID == "" || targetID == actor {
			continue
		}
		if _, dup := seen[targetID]; dup {
			continue
		}
		seen[targetID] = struct{}{}
		cte, args, err := r.AuthorizedIssues(ctx, tx, targetID, "", issues.ReadDetail)
		if err != nil {
			return err
		}
		var targetRole *projects.Role
		if err := tx.QueryRow(ctx, cte+` SELECT read_role FROM authorized_issues WHERE id=$4::uuid`, append(args, issueID)...).Scan(&targetRole); err != nil || targetRole == nil {
			continue
		}
		if noteID != nil && noteVisibility == "private" && *targetRole < projects.Developer {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_mentions (issue_id, note_id, actor_id, mentioned_actor_id, source_kind)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5) ON CONFLICT DO NOTHING`, issueID, noteID, actor, targetID, kind); err != nil {
			return err
		}
	}
	return nil
}
