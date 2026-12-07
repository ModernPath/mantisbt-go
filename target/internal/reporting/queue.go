package reporting

import (
	"context"
	"errors"

	"mantisbtmodern.local/pilot/internal/formatting"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

const OrdinaryPageSize int64 = 20

var (
	ErrInvalidFilter      = errors.New("invalid issue filter")
	ErrFilterUnavailable  = errors.New("filter unavailable")
	ErrSummaryUnavailable = errors.New("summary unavailable")
)

type Request struct {
	Actor, Project, Issue, Session string
	View, Filter, Search, Status   string
	Page                           int64
	ExplicitPage                   bool
	Compatibility                  *CompatibilityFilter
	RawQueryBytes                  int
}

type Column string

const (
	ID      Column = "id"
	Summary Column = "summary"
	Project Column = "project"
	Status  Column = "status"
)

type Settings struct {
	Columns        []Column
	Sticky         bool
	RefreshMinutes int
}

// Normalize fixes the projection before it reaches the renderer. The database
// reader always selects the same typed columns.
func (s Settings) Normalize() Settings {
	columns := make([]Column, 0, len(s.Columns))
	seen := make(map[Column]bool, len(s.Columns))
	for _, column := range s.Columns {
		switch column {
		case ID, Summary, Project, Status:
			if !seen[column] {
				columns = append(columns, column)
				seen[column] = true
			}
		}
	}
	if len(columns) == 0 {
		columns = []Column{ID, Summary, Project, Status}
	}
	s.Columns = columns
	return s
}

type Row struct {
	ID, Summary, Project, Status string
	RecentlyChanged              bool
}

type Counts struct {
	New, InProgress, Resolved int64
}

type Queue struct {
	Project       projects.Project
	Rows          []Row
	Details       *issues.Details
	Conversation  *issues.ImportedConversation
	Relationships *issues.RelationshipPanel `json:"-"`
	Formatting    *formatting.Context       `json:"-"`
	Settings      Settings
	Compatibility *CompatibilityFilter
	Counts        Counts
	Total         int64
	Page          int64
	PageSize      int64
	Previous      int64
	Next          int64
}

type Reader interface {
	ReadQueue(context.Context, Request) (Queue, error)
}

// ResolvePage finds page links without evaluating an offset for an empty or
// past-last page. Compatibility mode clamps a past-last request.
func ResolvePage(requested, total, size int64, clamp bool) (page, previous, next int64) {
	if total == 0 {
		if clamp {
			return 1, 0, 0
		}
		return requested, 0, 0
	}
	last := (total-1)/size + 1
	if requested > last {
		if !clamp {
			return requested, last, 0
		}
		requested = last
	}
	if requested > 1 {
		previous = requested - 1
	}
	if requested < last {
		next = requested + 1
	}
	return requested, previous, next
}
