package issues

import (
	"context"
	"errors"

	"mantisbtmodern.local/pilot/internal/projects"
)

var (
	ErrInvalidIssueMove     = errors.New("invalid issue move")
	ErrIssueMoveForbidden   = errors.New("issue move forbidden")
	ErrIssueMoveStale       = errors.New("issue move revision no longer current")
	ErrIssueMoveMapping     = errors.New("issue move destination mapping unavailable")
	ErrIssueMoveUnavailable = errors.New("issue move capability unavailable")
)

type IssueMoveDraft struct {
	IssueID, DestinationID string
	Revision               int64
	Note                   *string
}

func (draft IssueMoveDraft) Normalize() (IssueMoveDraft, error) {
	if !ValidID(draft.IssueID) || !ValidID(draft.DestinationID) || draft.Revision < 1 {
		return IssueMoveDraft{}, ErrInvalidIssueMove
	}
	if draft.Note != nil {
		note, valid := normalizedNoteBody(*draft.Note)
		if !valid {
			return IssueMoveDraft{}, ErrInvalidNote
		}
		draft.Note = &note
	}
	return draft, nil
}

// IssueMoveResult is empty when a committed move leaves the caller unable to
// read the moved issue in its destination.
type IssueMoveResult struct {
	IssueID, ProjectID string
	Revision           int64
}

type IssueMover interface {
	MoveIssue(ctx context.Context, actor string, draft IssueMoveDraft) (IssueMoveResult, error)
}

// IssueMoveScope contains authoritative source values under the caller's
// locks. The destination policy never takes a mapping from the request.
type IssueMoveScope struct {
	IssueID, SourceProjectID, DestinationProjectID string
	Current                                        IssueMoveState
}

// IssueMovePolicies supplies Projects decisions under the same authorization
// guards as the write. A destination decision requires current project
// discoverability, enablement and report admission even if issue read would be
// refused; category, version and typed-field mappings must also be verified.
type IssueMovePolicies interface {
	IssueMoveThreshold(ctx context.Context, query projects.Query, sourceProjectID string) (projects.Role, error)
	IssueMoveDestination(ctx context.Context, query projects.Query, actor string, scope IssueMoveScope) (IssueMoveDestination, error)
}

type IssueMoveVersions struct {
	Version, FixedIn, Target string
}

// IssueMoveField uses the persisted issue custom-field value shapes. A nil value
// in every slot represents an empty stored row.
type IssueMoveField struct {
	ID      int
	Text    *string
	Choices []string
	Date    *int64
}

type IssueMoveState struct {
	CategoryID string
	Status     projects.IssueStatus
	Resolution projects.IssueResolution
	Versions   IssueMoveVersions
	Fields     []IssueMoveField
}

type IssueMoveCategoryEligibility uint8

const (
	IssueMoveCategoryUnverified IssueMoveCategoryEligibility = iota
	IssueMoveCategoryIneligible
	IssueMoveCategoryRetain
)

// SameName and Default carry only Projects-verified eligible category IDs that
// storage and both authorized readers can represent.
type IssueMoveCategory struct {
	SourceEligibility IssueMoveCategoryEligibility
	SameName          []string
	Default           string
}

type IssueMoveFieldMapping struct {
	SourceID    int
	Destination IssueMoveField
}

// IssueMoveDestination comes from the guarded Projects snapshot, not from the
// request. FieldsVerified distinguishes an empty policy from a missing one.
type IssueMoveDestination struct {
	Category       IssueMoveCategory
	Workflow       projects.IssueWritePolicy
	Versions       *IssueMoveVersions
	FieldsVerified bool
	Fields         []IssueMoveFieldMapping
}

// PlanIssueMove selects representable destination values without writing either
// issue scope. The caller must hold the move guards and verify authorization.
func PlanIssueMove(current IssueMoveState, destination IssueMoveDestination) (IssueMoveState, error) {
	category, ok := moveCategory(current.CategoryID, destination.Category)
	if !ok || !destination.FieldsVerified || destination.Workflow.Validate() != nil {
		return IssueMoveState{}, ErrIssueMoveMapping
	}
	status, ok := destination.Workflow.Status(current.Status.Code)
	if !ok || status != current.Status {
		return IssueMoveState{}, ErrIssueMoveMapping
	}
	resolution, ok := destination.Workflow.Lifecycle.Resolution(current.Resolution.Code)
	if !ok || resolution != current.Resolution {
		return IssueMoveState{}, ErrIssueMoveMapping
	}
	versions := IssueMoveVersions{}
	if destination.Versions != nil {
		versions = *destination.Versions
	}
	if (current.Versions.Version == "") != (versions.Version == "") ||
		(current.Versions.FixedIn == "") != (versions.FixedIn == "") ||
		(current.Versions.Target == "") != (versions.Target == "") {
		return IssueMoveState{}, ErrIssueMoveMapping
	}
	fields, err := moveFields(current.Fields, destination.Fields)
	if err != nil {
		return IssueMoveState{}, err
	}
	return IssueMoveState{CategoryID: category, Status: status, Resolution: resolution, Versions: versions, Fields: fields}, nil
}

func moveCategory(source string, policy IssueMoveCategory) (string, bool) {
	if !ValidID(source) {
		return "", false
	}
	switch policy.SourceEligibility {
	case IssueMoveCategoryRetain:
		return source, true
	case IssueMoveCategoryIneligible:
		switch len(policy.SameName) {
		case 0:
			return policy.Default, ValidID(policy.Default) && policy.Default != source
		case 1:
			candidate := policy.SameName[0]
			return candidate, ValidID(candidate) && candidate != source
		}
	}
	return "", false
}

func moveFields(source []IssueMoveField, mappings []IssueMoveFieldMapping) ([]IssueMoveField, error) {
	bySource := make(map[int]IssueMoveField, len(mappings))
	destinationIDs := make(map[int]struct{}, len(mappings))
	for _, mapping := range mappings {
		if _, exists := bySource[mapping.SourceID]; exists {
			return nil, ErrIssueMoveMapping
		}
		if _, exists := destinationIDs[mapping.Destination.ID]; exists || mapping.Destination.ID < 1 {
			return nil, ErrIssueMoveMapping
		}
		bySource[mapping.SourceID] = mapping.Destination
		destinationIDs[mapping.Destination.ID] = struct{}{}
	}
	result := make([]IssueMoveField, 0, len(mappings))
	seen := make(map[int]struct{}, len(source))
	for _, field := range source {
		if _, exists := seen[field.ID]; exists || field.ID < 1 {
			return nil, ErrIssueMoveMapping
		}
		seen[field.ID] = struct{}{}
		if field.Text == nil && field.Choices == nil && field.Date == nil {
			continue
		}
		destination, ok := bySource[field.ID]
		if !ok || !sameMoveValueShape(field, destination) {
			return nil, ErrIssueMoveMapping
		}
		result = append(result, destination)
	}
	if len(result) != len(mappings) {
		return nil, ErrIssueMoveMapping
	}
	return result, nil
}

func sameMoveValueShape(source, destination IssueMoveField) bool {
	switch {
	case source.Text != nil && source.Choices == nil && source.Date == nil:
		return destination.Text != nil && destination.Choices == nil && destination.Date == nil && *destination.Text == *source.Text
	case source.Date != nil && source.Text == nil && source.Choices == nil:
		return destination.Date != nil && destination.Text == nil && destination.Choices == nil && *destination.Date == *source.Date
	case source.Choices != nil && source.Text == nil && source.Date == nil:
		// The Projects mapping establishes semantic equivalence for enum choices.
		return destination.Choices != nil && destination.Text == nil && destination.Date == nil &&
			len(destination.Choices) == len(source.Choices) && distinctMoveChoices(destination.Choices)
	default:
		return false
	}
}

func distinctMoveChoices(values []string) bool {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if _, exists := seen[value]; exists {
			return false
		}
		seen[value] = struct{}{}
	}
	return true
}
