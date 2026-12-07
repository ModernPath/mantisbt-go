package app

import "mantisbtmodern.local/pilot/internal/identity"

type IssueProfiles struct {
	Identity *identity.Service
}

func (p IssueProfiles) Username(actorID string) (string, bool) {
	profile, ok := p.Identity.Profile(actorID)
	return profile.Username, ok
}
