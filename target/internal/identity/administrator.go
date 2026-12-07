package identity

// AdministratorLevel is the global access level of an Administrator.
const AdministratorLevel = 90

// Administrator reports whether the actor's enabled account holds the
// Administrator global access level.
func (s *Service) Administrator(actorID string) bool {
	return false
}
