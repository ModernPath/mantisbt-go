package app

import (
	"context"
	"errors"
	"slices"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
)

// TokenProjects gives Identity's token service the owner's visible projects
// through Projects' one visibility rule (EC-1, EC-5).
type TokenProjects struct {
	Reader projects.Reader
}

func (p TokenProjects) Visible(ctx context.Context, actor string) ([]identity.ProjectRef, error) {
	visible, err := p.Reader.List(ctx, actor)
	if err != nil {
		return nil, err
	}
	refs := make([]identity.ProjectRef, 0, len(visible))
	for _, project := range visible {
		refs = append(refs, identity.ProjectRef{ID: project.ID, Name: project.Name})
	}
	return refs, nil
}

// TokenScope checks an operation of an authenticated token against the
// owner's current project access and the token's scope.
type TokenScope struct {
	Projects projects.Reader
}

// Authorize returns projects.ErrUnavailable when the owner cannot see the
// project now and identity.ErrInsufficientScope when the token's scope does
// not cover the operation on the project. The owner's current visibility is
// checked first (SR-348-0 c:002845c8).
func (c TokenScope) Authorize(ctx context.Context, token identity.Token, operation identity.Operation, projectID string) error {
	if _, err := c.Projects.Lookup(ctx, token.OwnerID, projectID); err != nil {
		if errors.Is(err, projects.ErrUnavailable) {
			return projects.ErrUnavailable
		}
		return err
	}
	if !slices.Contains(token.Scope.Operations, operation) || !slices.Contains(token.Scope.Projects, projectID) {
		return identity.ErrInsufficientScope
	}
	return nil
}
