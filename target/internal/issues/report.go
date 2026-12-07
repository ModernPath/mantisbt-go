package issues

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"mantisbtmodern.local/pilot/internal/id"
)

var (
	ErrProjectUnavailable = errors.New("reporting project unavailable")
	ErrSubmissionConflict = errors.New("report submission key already used")
)

const (
	ReportAttachmentScalarBytes = 3 << 20
	ReportAttachmentScalarParts = 8
)

func ValidID(value string) bool { return id.IsCanonical(value) }

type InitialState struct {
	Status, Resolution, Visibility string
}

type Category struct {
	ID, ProjectID, Name, DefaultHandler string
	Enabled                             bool
}

type Project struct {
	ID, Name   string
	Initial    InitialState
	Categories []Category
}

type Report struct {
	Project, Category, Summary, Description, Steps, Additional string
	Attachments                                                ParentAttachmentBatch `json:"-"`
}

type FieldError struct {
	Field, Code, Message string
}

// ReportingProjects is the Issues-owned view of current Projects access and configuration.
type ReportingProjects interface {
	ReportProject(context.Context, string, string) (Project, error)
}

type ReportStore interface {
	SaveReport(context.Context, string, string, Report, InitialState) (string, error)
}

type reportAttachmentPolicyStore interface {
	ReportAttachmentPolicy(context.Context, string, string) (AttachmentUploadPolicy, error)
}

type Reporting struct {
	projects ReportingProjects
	store    ReportStore
}

func NewReporting(projects ReportingProjects, store ReportStore) *Reporting {
	return &Reporting{projects: projects, store: store}
}

// AttachmentPolicy supplies the picker only when the normal report store enables uploads.
func (r *Reporting) AttachmentPolicy(ctx context.Context, actor, projectID string) (*AttachmentUploadPolicy, error) {
	store, available := r.store.(reportAttachmentPolicyStore)
	if !available {
		return nil, nil
	}
	policy, err := store.ReportAttachmentPolicy(ctx, actor, projectID)
	if errors.Is(err, ErrAttachmentUploadForbidden) || errors.Is(err, ErrProjectUnavailable) || errors.Is(err, ErrAttachmentUploadTooLarge) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &policy, nil
}

// Open checks current access and constructs the shared form and submission options.
// UR-265-0 and SR-321-0
func (r *Reporting) Open(ctx context.Context, actor, projectID string) (Project, error) {
	project, err := r.projects.ReportProject(ctx, actor, projectID)
	if err != nil {
		return Project{}, err
	}
	if project.ID != projectID {
		return Project{}, ErrProjectUnavailable
	}
	categories := make([]Category, 0, len(project.Categories))
	for _, category := range project.Categories {
		if category.ProjectID == projectID && category.Enabled && category.DefaultHandler == "" && ValidID(category.ID) {
			categories = append(categories, category)
		}
	}
	project.Categories = categories
	return project, nil
}

// Submit rechecks access and validation before the store may consult a prior receipt.
// SR-321-0 and SR-322-0
func (r *Reporting) Submit(ctx context.Context, actor, submissionKey string, report Report) (string, Project, []FieldError, error) {
	project, err := r.Open(ctx, actor, report.Project)
	if err != nil {
		return "", Project{}, nil, err
	}
	invalid := validateReport(project, report)
	if len(invalid) != 0 {
		return "", project, invalid, nil
	}
	id, err := r.store.SaveReport(ctx, actor, submissionKey, report, project.Initial)
	return id, project, nil, err
}

func validateReport(project Project, report Report) []FieldError {
	var invalid []FieldError
	eligible := false
	for _, category := range project.Categories {
		if category.ID == report.Category {
			eligible = true
			break
		}
	}
	if !eligible {
		invalid = append(invalid, FieldError{"category", "category_invalid", "Choose an available pilot category."})
	}
	if strings.TrimSpace(report.Summary) == "" || strings.ContainsAny(report.Summary, "\r\n") || utf8.RuneCountInString(report.Summary) > 128 {
		invalid = append(invalid, FieldError{"summary", "summary_invalid", "Enter a single-line summary up to 128 characters."})
	}
	if strings.TrimSpace(report.Description) == "" || utf8.RuneCountInString(report.Description) > 65535 {
		invalid = append(invalid, FieldError{"description", "description_invalid", "Enter a description up to 65,535 characters."})
	}
	if utf8.RuneCountInString(report.Steps) > 65535 {
		invalid = append(invalid, FieldError{"steps", "steps_invalid", "Keep reproduction steps within 65,535 characters."})
	}
	if utf8.RuneCountInString(report.Additional) > 65535 {
		invalid = append(invalid, FieldError{"additional", "additional_invalid", "Keep additional information within 65,535 characters."})
	}
	return invalid
}
