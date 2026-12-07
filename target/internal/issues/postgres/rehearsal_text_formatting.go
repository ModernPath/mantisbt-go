package postgres

import (
	"context"
	"errors"
	"net/url"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/formatting"
	"mantisbtmodern.local/pilot/internal/issues"
)

// TextFormatting reads the profile of an already authorized issue's owning
// project and resolves only requested references visible in this snapshot.
func (r *IssueReader) TextFormatting(ctx context.Context, tx pgx.Tx, actor, owningProjectID string, texts ...string) (formatting.Context, error) {
	var profile formatting.Context
	err := tx.QueryRow(ctx, `SELECT markdown, auto_links, issue_links
		FROM issue_rehearsal_text_profiles WHERE project_id=$1::uuid`, owningProjectID).Scan(
		&profile.Markdown, &profile.AutoLinks, &profile.IssueLinks)
	if errors.Is(err, pgx.ErrNoRows) {
		return profile, nil
	}
	if err != nil || !profile.IssueLinks {
		return profile, err
	}
	ids := formatting.ReferenceIDs(texts...)
	if len(ids) == 0 {
		return profile, nil
	}

	// The queue's current scope does not constrain a link. The destination
	// must instead pass the same access checks as opening its issue details.
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return formatting.Context{}, err
	}
	rows, err := tx.Query(ctx, cte+`SELECT legacy_issue_id, project_id::text, id::text
		FROM authorized_issues WHERE legacy_issue_id=ANY($4::bigint[])`, append(args, ids)...)
	if err != nil {
		return formatting.Context{}, err
	}
	defer rows.Close()
	profile.References = make(map[int64]string)
	for rows.Next() {
		var legacyID int64
		var projectID, issueID string
		if err := rows.Scan(&legacyID, &projectID, &issueID); err != nil {
			return formatting.Context{}, err
		}
		profile.References[legacyID] = "/workspace?project=" + url.QueryEscape(projectID) + "&issue=" + url.QueryEscape(issueID)
	}
	if err := rows.Err(); err != nil {
		return formatting.Context{}, err
	}
	return profile, nil
}
