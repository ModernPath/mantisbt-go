package projects

import (
	"context"
	"errors"
)

var ErrUnavailable = errors.New("project unavailable")

type Project struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Reader exposes the currently visible project directory (SR-324-0).
type Reader interface {
	List(context.Context, string) ([]Project, error)
	Lookup(context.Context, string, string) (Project, error)
}
