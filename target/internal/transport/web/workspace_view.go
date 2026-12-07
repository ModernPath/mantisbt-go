package web

import (
	"net/url"
	"strconv"

	"mantisbtmodern.local/pilot/internal/formatting"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

type workspaceView struct {
	Account                             string
	Project                             projects.Project
	CanReport, IssueRequested, Ordinary bool
	Search, Status, ResetURL            string
	FilterPanel                         *filterPanel
	NumericJumpToken                    string
	Counts                              reporting.Counts
	Headers                             []string
	Rows                                []workspaceRow
	Details                             *issues.Details
	Conversation                        *importedConversationView
	Formatting                          *formatting.Context
	NoteCreate                          *noteCreateForm
	AttachmentUploadURL                 string
	Relationships                       *relationshipPanelView
	TriageReview                        *triageReviewForm
	Refresh, First, Last, Total         int64
	ProjectPickerURL, ReportEntry       string
	CurrentURL, PreviousURL, NextURL    string
	PreviousIssue, NextIssue            string
}

type workspaceRow struct {
	ID              string
	RecentlyChanged bool
	Cells           []workspaceCell
}

type workspaceCell struct {
	Text, Link string
}

var queueColumnLabels = map[reporting.Column]string{
	reporting.ID: "ID", reporting.Summary: "Summary", reporting.Project: "Project", reporting.Status: "Status",
}

func workspaceViewFrom(queue reporting.Queue, req reporting.Request, account string, canReport, issueRequested bool) workspaceView {
	view := workspaceView{
		Account: account, Project: queue.Project, CanReport: canReport, IssueRequested: issueRequested,
		Ordinary: req.View == "", Search: req.Search, Status: req.Status,
		ResetURL: queueURL(reporting.Request{Project: req.Project}, 0, ""),
		Counts:   queue.Counts, Details: queue.Details, Total: queue.Total,
		CurrentURL:       queueURL(req, queue.Page, ""),
		ProjectPickerURL: projectsPath,
		Formatting:       activeTextFormatting(queue.Formatting),
	}
	if queue.Details != nil && queue.Conversation != nil {
		view.Conversation = importedConversationFrom(queue.Details.ID, *queue.Conversation)
		view.Conversation.Formatting = view.Formatting
	}
	if req.View != "" {
		view.ProjectPickerURL = filterURL(projectsPath, req)
	}
	if queue.Details == nil && queue.Settings.RefreshMinutes > 0 {
		view.Refresh = int64(queue.Settings.RefreshMinutes) * 60
	}
	if queue.Previous > 0 {
		view.PreviousURL = queueURL(req, queue.Previous, "")
	}
	if queue.Next > 0 {
		view.NextURL = queueURL(req, queue.Next, "")
	}
	links := false
	for _, column := range queue.Settings.Columns {
		view.Headers = append(view.Headers, queueColumnLabels[column])
		links = links || column == reporting.ID || column == reporting.Summary
	}
	if !links {
		view.Headers = append(view.Headers, "Issue")
	}
	for _, issue := range queue.Rows {
		row := workspaceRow{ID: issue.ID, RecentlyChanged: issue.RecentlyChanged}
		target := queueURL(req, queue.Page, issue.ID)
		for _, column := range queue.Settings.Columns {
			switch column {
			case reporting.ID:
				row.Cells = append(row.Cells, workspaceCell{issue.ID, target})
			case reporting.Summary:
				row.Cells = append(row.Cells, workspaceCell{issue.Summary, target})
			case reporting.Project:
				row.Cells = append(row.Cells, workspaceCell{Text: issue.Project})
			case reporting.Status:
				row.Cells = append(row.Cells, workspaceCell{Text: issue.Status})
			}
		}
		if !links {
			row.Cells = append(row.Cells, workspaceCell{"Open issue", target})
		}
		view.Rows = append(view.Rows, row)
	}
	if len(view.Rows) != 0 {
		view.First = (queue.Page-1)*queue.PageSize + 1
		view.Last = view.First + int64(len(view.Rows)) - 1
	}
	return view
}

func queueURL(req reporting.Request, page int64, issue string) string {
	values := url.Values{}
	if req.Project != "" {
		values.Set("project", req.Project)
	}
	if req.View != "" {
		values.Set("view", req.View)
	}
	if req.Filter != "" {
		values.Set("filter", req.Filter)
	}
	if req.Search != "" {
		values.Set("q", req.Search)
	}
	if req.Status != "" {
		values.Set("status", req.Status)
	}
	if page > 1 || (page == 1 && req.ExplicitPage) {
		values.Set("page", strconv.FormatInt(page, 10))
	}
	if issue != "" {
		values.Set("issue", issue)
	}
	query := values.Encode()
	if query == "" {
		return workspacePath
	}
	return workspacePath + "?" + query
}
