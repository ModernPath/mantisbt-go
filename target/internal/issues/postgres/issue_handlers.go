package postgres

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

const issueHandlerPageSize = 25

func (r *IssueReader) readIssueWritePolicy(ctx context.Context, tx pgx.Tx, projectID string) (projects.IssueWritePolicy, error) {
	policies, ok := r.projects.(projects.IssueWritePolicies)
	if !ok {
		return projects.IssueWritePolicy{}, nil
	}
	policy, err := policies.IssueWritePolicy(ctx, tx, projectID)
	if errors.Is(err, projects.ErrInvalidIssueWritePolicy) {
		return projects.IssueWritePolicy{}, nil
	}
	return policy, err
}

func (r *IssueReader) issueEditControls(ctx context.Context, tx pgx.Tx, policy projects.IssueWritePolicy, state issueWriteState) (*issues.IssueEditControls, error) {
	controls := r.issueEditPermissions(policy, state)
	if controls == nil || !controls.CanAssign {
		return controls, nil
	}
	page, err := r.issueHandlers(ctx, tx, state.projectID, policy.HandleThreshold, "", issues.IssueHandler{})
	controls.Candidates, controls.NextCandidate = page.Candidates, page.Next
	return controls, err
}

func (r *IssueReader) issueEditPermissions(policy projects.IssueWritePolicy, state issueWriteState) *issues.IssueEditControls {
	status, ok := policy.CurrentStatus(state.status, state.numericStatus)
	if !ok || state.role == nil || !state.role.Valid() ||
		(!policy.Precedes(status.Code, policy.ReadOnlyStatus) && *state.role < policy.ReadOnlyOverride) {
		return nil
	}
	controls := &issues.IssueEditControls{Revision: state.revision, Priority: state.priority,
		CanEdit: *state.role >= policy.UpdateThreshold, CanAssign: *state.role >= policy.AssignThreshold}
	controls.Assignee = val(state.assignee)
	if controls.Assignee != "" {
		controls.AssigneeName, _ = r.profiles.Username(controls.Assignee)
	}
	return controls
}

// Epic 942 A2: the ordinary selector and the write use the same owning-project
// threshold and current Identity roster. The cursor carries no authorization.
func (r *IssueReader) ListIssueHandlers(ctx context.Context, actor, issueID, query, after string) (issues.IssueHandlerPage, error) {
	if actor == "" || !issues.ValidID(issueID) {
		return issues.IssueHandlerPage{}, issues.ErrIssueUnavailable
	}
	if len(query) > 256 || !utf8.ValidString(query) || len(after) > 1024 {
		return issues.IssueHandlerPage{}, issues.ErrInvalidIssueEdit
	}
	var cursor issues.IssueHandler
	if after != "" {
		value, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil || json.Unmarshal(value, &cursor) != nil || cursor.ID == "" {
			return issues.IssueHandlerPage{}, issues.ErrInvalidIssueEdit
		}
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.IssueHandlerPage{}, err
	}
	defer rollbackNoteTransaction(tx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.IssueHandlerPage{}, err
	}
	var state issueWriteState
	err = tx.QueryRow(ctx, cte+`SELECT project_id::text, read_role, status, legacy_status FROM authorized_issues WHERE id=$4::uuid`,
		append(args, issueID)...).Scan(&state.projectID, &state.role, &state.status, &state.numericStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.IssueHandlerPage{}, issues.ErrIssueUnavailable
	}
	if err != nil {
		return issues.IssueHandlerPage{}, err
	}
	policy, err := r.readIssueWritePolicy(ctx, tx, state.projectID)
	if err != nil {
		return issues.IssueHandlerPage{}, err
	}
	if controls := r.issueEditPermissions(policy, state); controls == nil || !controls.CanAssign {
		return issues.IssueHandlerPage{}, issues.ErrIssueEditForbidden
	}
	page, err := r.issueHandlers(ctx, tx, state.projectID, policy.HandleThreshold, query, cursor)
	if err != nil {
		return issues.IssueHandlerPage{}, err
	}
	return page, tx.Commit(ctx)
}

func (r *IssueReader) issueHandlers(ctx context.Context, tx pgx.Tx, projectID string, threshold projects.Role, query string, cursor issues.IssueHandler) (issues.IssueHandlerPage, error) {
	page := issues.IssueHandlerPage{Candidates: make([]issues.IssueHandler, 0, issueHandlerPageSize)}
	roster, ok := r.profiles.(interface{ EnabledIssueHandlers() []issues.IssueHandler })
	if !ok {
		return page, nil
	}
	handlers := roster.EnabledIssueHandlers()
	compare := func(a, b issues.IssueHandler) int {
		if order := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	}
	slices.SortFunc(handlers, compare)
	query = strings.ToLower(strings.TrimSpace(query))
	for _, handler := range handlers {
		if (cursor.ID != "" && compare(handler, cursor) <= 0) ||
			(query != "" && !strings.Contains(strings.ToLower(handler.Name), query)) {
			continue
		}
		err := r.checkIssueHandler(ctx, tx, projectID, handler.ID, threshold)
		if errors.Is(err, issues.ErrIssueHandlerUnavailable) {
			continue
		}
		if err != nil {
			return issues.IssueHandlerPage{}, err
		}
		if len(page.Candidates) == issueHandlerPageSize {
			encoded, err := json.Marshal(page.Candidates[len(page.Candidates)-1])
			if err != nil {
				return issues.IssueHandlerPage{}, err
			}
			page.Next = base64.RawURLEncoding.EncodeToString(encoded)
			break
		}
		page.Candidates = append(page.Candidates, handler)
	}
	return page, nil
}
