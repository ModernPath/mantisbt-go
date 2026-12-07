package issues

import (
	"time"

	"mantisbtmodern.local/pilot/internal/formatting"
)

type NoteRevisionSeries struct {
	IssueID         string
	ProjectID       string
	NoteID          string
	SelectedVersion int64
	Revisions       []NoteRevision
	Formatting      *formatting.Context `json:"-"`
}

type NoteRevision struct {
	Version   int64
	Editor    string
	Before    string
	After     string
	CreatedAt time.Time
}
