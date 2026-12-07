package triage

import (
	"context"

	"mantisbtmodern.local/pilot/internal/id"
)

// AttachDecisions wires the optional explicit decision flow at startup.
func (s *Runs) AttachDecisions(decisions Decisions) {
	s.decisions = decisions
}

func (s *Runs) Decide(ctx context.Context, actor string, draft DecisionDraft) (RunView, error) {
	if s.decisions == nil || !s.accountActive(actor) || !id.IsCanonical(draft.RunID) || !id.IsCanonical(draft.ActionID) {
		return RunView{}, ErrUnavailable
	}
	if draft.Choice != ApproveDuplicate && draft.Choice != DismissProposal {
		return RunView{}, ErrInvalidRequest
	}
	state, err := s.decisions.Decide(ctx, actor, draft)
	if err != nil {
		return RunView{}, err
	}
	return decidedView(state)
}

func decidedView(state DecisionState) (RunView, error) {
	view := RunView{ID: state.RunID, SourceIssue: state.SourceIssue, SourceProject: state.ProjectID}
	switch state.Choice {
	case ApproveDuplicate:
		view.Status, view.RelationshipID = RunApplied, state.RelationshipID
		view.OriginalIssue, view.OriginalProject = state.OriginalIssue, state.ProjectID
	case DismissProposal:
		view.Status = RunDismissed
	default:
		return RunView{}, ErrUnavailable
	}
	return view, nil
}
