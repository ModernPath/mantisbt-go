package projects

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
)

// ErrAdminProjectNotFound is returned for missing, malformed, hidden, or non-manageable projects.
var ErrAdminProjectNotFound = errors.New("manageable project not found")

// SiteAuthority represents the caller's synthetic site-level administration scope.
type SiteAuthority string

const (
	SiteAuthorityNone          SiteAuthority = ""
	SiteAuthorityManager       SiteAuthority = "site_manager"
	SiteAuthorityAdministrator SiteAuthority = "site_administrator"
)

// AdminSortField selects the column for project administration sorting.
type AdminSortField string

const (
	AdminSortName   AdminSortField = "name"
	AdminSortStatus AdminSortField = "status"
)

// AdminSortDir selects the direction for project administration sorting.
type AdminSortDir string

const (
	AdminSortAsc  AdminSortDir = "ASC"
	AdminSortDesc AdminSortDir = "DESC"
)

// AdminProject represents a single manageable project node in the administration projection.
// UR-284-0 / SR-341-0
type AdminProject struct {
	ID              string
	Name            string
	Status          string
	Enabled         bool
	IsPublic        bool
	ParentProjectID string
	Depth           int
}

// GovernanceReader reads manageable projects independently of the ordinary workspace chooser.
// SR-341-0
type GovernanceReader interface {
	ListManageable(ctx context.Context, actorID string, authority SiteAuthority, sortField AdminSortField, sortDir AdminSortDir) ([]AdminProject, error)
	LookupManageable(ctx context.Context, actorID string, authority SiteAuthority, projectID string) (AdminProject, error)
}

func statusRank(status string) int {
	switch status {
	case "development":
		return 1
	case "release":
		return 2
	case "stable":
		return 3
	case "obsolete":
		return 4
	default:
		return 99
	}
}

// ProjectAdminHierarchy filters parent links to the eligible set, sorts each sibling group
// independently, and flattens the forest in pre-order depth-first order.
// UR-284-0 / SR-341-0
func ProjectAdminHierarchy(nodes []AdminProject, sortField AdminSortField, sortDir AdminSortDir) []AdminProject {
	if len(nodes) == 0 {
		return nil
	}
	byID := make(map[string]AdminProject, len(nodes))
	for _, n := range nodes {
		n.Depth = 0
		byID[n.ID] = n
	}

	children := make(map[string][]AdminProject)
	var roots []AdminProject
	for _, n := range nodes {
		if n.ParentProjectID != "" {
			if _, ok := byID[n.ParentProjectID]; ok {
				children[n.ParentProjectID] = append(children[n.ParentProjectID], n)
				continue
			}
		}
		n.ParentProjectID = ""
		roots = append(roots, n)
	}

	compareNodes := func(a, b AdminProject) int {
		var order int
		switch sortField {
		case AdminSortStatus:
			order = cmp.Compare(statusRank(a.Status), statusRank(b.Status))
		default:
			order = strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
			if order == 0 {
				order = strings.Compare(a.Name, b.Name)
			}
		}
		if order != 0 {
			if sortDir == AdminSortDesc {
				return -order
			}
			return order
		}
		if nameOrder := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); nameOrder != 0 {
			return nameOrder
		}
		if nameOrder := strings.Compare(a.Name, b.Name); nameOrder != 0 {
			return nameOrder
		}
		return strings.Compare(a.ID, b.ID)
	}

	out := make([]AdminProject, 0, len(nodes))
	var walk func(list []AdminProject, depth int)
	walk = func(list []AdminProject, depth int) {
		slices.SortFunc(list, compareNodes)
		for _, item := range list {
			item.Depth = depth
			out = append(out, item)
			if kids := children[item.ID]; len(kids) > 0 {
				walk(kids, depth+1)
			}
		}
	}
	walk(roots, 0)
	return out
}
