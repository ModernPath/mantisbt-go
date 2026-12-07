package identity

// Profile is the account projection safe for an authorized view.
type Profile struct {
	Username    string
	DisplayName string
}

// Profile resolves the presentation fields of a verified actor.
// SR-325-0
func (s *Service) Profile(actorID string) (Profile, bool) {
	account, ok := s.accounts[actorID]
	if !ok || !account.Enabled {
		return Profile{}, false
	}
	return Profile{Username: account.Username, DisplayName: account.DisplayName}, true
}

// EnabledProfiles returns the immutable pilot Identity roster for scoped selectors.
func (s *Service) EnabledProfiles() map[string]Profile {
	profiles := make(map[string]Profile, len(s.accounts))
	for id, account := range s.accounts {
		if account.Enabled {
			profiles[id] = Profile{Username: account.Username, DisplayName: account.DisplayName}
		}
	}
	return profiles
}
