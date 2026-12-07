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
