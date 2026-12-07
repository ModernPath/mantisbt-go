package projects

import "context"

// LifecycleFieldAction selects the owning project's action-specific required fields.
type LifecycleFieldAction string

const (
	LifecycleFieldsResolve LifecycleFieldAction = "resolve"
	LifecycleFieldsClose   LifecycleFieldAction = "close"
)

type LifecycleFieldDecision uint8

const (
	LifecycleFieldsUnverified LifecycleFieldDecision = iota
	LifecycleFieldsAllowed
	LifecycleFieldsDenied
)

// LifecycleFieldRules is implemented by the Projects metadata adapter. The
// guarded Issues transaction supplies query, current project and verified actor.
// A missing definition or an incomplete mapping is unverified. A verified empty
// required-field set, or one whose applicable values all validate, is allowed.
type LifecycleFieldRules interface {
	CheckLifecycleFields(ctx context.Context, query Query, actor, projectID, issueID string, action LifecycleFieldAction) (LifecycleFieldDecision, error)
}
