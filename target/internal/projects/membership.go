package projects

import (
	"context"
	"errors"
)

var (
	// ErrRoleCeiling is returned when an actor attempts to grant a role higher than their own ceiling or an invalid role.
	ErrRoleCeiling = errors.New("target role exceeds actor ceiling")
	// ErrUnknownActor is returned when granting membership to an unknown actor ID.
	ErrUnknownActor = errors.New("unknown actor")
)

// RosterEntry represents one member's direct or inherited role in a project roster.
// UR-297-0 / SR-359-0
type RosterEntry struct {
	ActorID string
	Role    Role
	Source  string // "direct", "global", "site_manager", "site_administrator"
}

// RosterPage is a bounded, deterministically ordered page of project roster entries.
// SR-359-0
type RosterPage struct {
	Entries []RosterEntry
	Total   int
	Limit   int
	Offset  int
}

// MembershipService manages project memberships, role ceilings, and durable site roles.
// SR-359-0
type MembershipService interface {
	ListRoster(ctx context.Context, actorID string, authority SiteAuthority, projectID string, limit, offset int) (RosterPage, error)
	GrantMember(ctx context.Context, actorID string, authority SiteAuthority, projectID, targetActorID string, role Role) error
	RevokeMember(ctx context.Context, actorID string, authority SiteAuthority, projectID, targetActorID string) error
	EffectiveSiteAuthority(ctx context.Context, actorID string, fallback SiteAuthority) (SiteAuthority, error)
}
