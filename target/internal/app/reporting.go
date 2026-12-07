package app

import (
	"context"
	"errors"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

type ReportingProjects struct {
	Reader projects.ReportingReader
}

func (p ReportingProjects) ReportProject(ctx context.Context, actor, projectID string) (issues.Project, error) {
	options, err := p.Reader.ReportOptions(ctx, actor, projectID)
	if errors.Is(err, projects.ErrUnavailable) {
		return issues.Project{}, issues.ErrProjectUnavailable
	}
	if err != nil {
		return issues.Project{}, err
	}
	project := issues.Project{
		ID: options.Project.ID, Name: options.Project.Name,
		Initial:    issues.InitialState(options.Initial),
		Categories: make([]issues.Category, 0, len(options.Categories)),
	}
	for _, category := range options.Categories {
		project.Categories = append(project.Categories, issues.Category{
			ID: category.ID, Name: category.Name, ProjectID: options.Project.ID, Enabled: true,
		})
	}
	return project, nil
}
