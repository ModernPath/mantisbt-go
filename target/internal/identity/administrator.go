package identity

import (
	"slices"
	"strconv"
)

// AdministratorLevel is the global access level of an Administrator
// (legacy ADMINISTRATOR, the default admin_site_threshold).
const AdministratorLevel = 90

// accessLevels are the global access levels an account file may hold.
var accessLevels = []string{"10", "25", "40", "55", "70", "90"}

// validAccessLevel accepts an absent field or exactly one of the legacy
// levels; an explicit 0, null or any other value is invalid.
// SR-358-0 c:1117ed2f
func validAccessLevel(raw []byte) bool {
	return raw == nil || slices.Contains(accessLevels, string(raw))
}

// Administrator reports whether the actor's enabled account holds the
// Administrator global access level. The level grants no project access.
// SR-358-0 c:1117ed2f
func (s *Service) Administrator(actorID string) bool {
	account, ok := s.accounts[actorID]
	return ok && account.Enabled && string(account.AccessLevel) == strconv.Itoa(AdministratorLevel)
}
