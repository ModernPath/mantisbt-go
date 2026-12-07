package app

import (
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
)

type IssueProfiles struct {
	Identity *identity.Service
}

func (p IssueProfiles) Username(actorID string) (string, bool) {
	profile, ok := p.Identity.Profile(actorID)
	return profile.Username, ok
}

// PilotActorSortLabels projects only effective sort labels from trusted startup accounts.
// A disabled account still has a name, while a deleted account uses the legacy alias fallback.
func PilotActorSortLabels(accounts []identity.Account, showRealName bool) map[string]string {
	labels := make(map[string]string, len(accounts))
	for _, account := range accounts {
		label := account.Username
		if showRealName && account.DisplayName != "" {
			label = account.DisplayName
		}
		labels[account.ID] = label
	}
	return labels
}

func (p IssueProfiles) EnabledIssueHandlers() []issues.IssueHandler {
	profiles := p.Identity.EnabledProfiles()
	handlers := make([]issues.IssueHandler, 0, len(profiles))
	for id, profile := range profiles {
		label := profile.DisplayName
		if label == "" {
			label = profile.Username
		}
		handlers = append(handlers, issues.IssueHandler{ID: id, Name: label})
	}
	return handlers
}
