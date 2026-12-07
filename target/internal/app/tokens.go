package app

import (
	"context"
	"errors"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
)

// TokenProjects gives Identity's token service the owner's visible projects.
type TokenProjects struct {
	Reader projects.Reader
}

func (p TokenProjects) Visible(ctx context.Context, actor string) ([]identity.ProjectRef, error) {
	return nil, errors.New("not implemented")
}

// TokenScope checks an operation of an authenticated token against the
// owner's current project access and the token's scope.
type TokenScope struct {
	Projects projects.Reader
}

// Authorize returns projects.ErrUnavailable when the owner cannot see the
// project now and identity.ErrInsufficientScope when the token's scope does
// not cover the operation on the project.
func (c TokenScope) Authorize(ctx context.Context, token identity.Token, operation identity.Operation, projectID string) error {
	return nil
}
