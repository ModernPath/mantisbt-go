package identity

import (
	"cmp"
	"context"
	"slices"
	"strings"
)

// SiteRoleReader supplies durable site_roles overrides without coupling identity to postgres.
// EC-1 / SR-371-0
type SiteRoleReader interface {
	SiteRoles(ctx context.Context) (map[string]string, error)
}

// AccountSummary is a read-only projection of an account for administration index/detail.
// UR-309-0 / SR-371-0
type AccountSummary struct {
	ID          string
	Username    string
	DisplayName string
	Enabled     bool
	SiteRole    string
}

// AccountPage is a bounded, deterministically ordered page of accounts.
type AccountPage struct {
	Entries []AccountSummary
	Total   int
	Limit   int
	Offset  int
}

// ListAccounts returns filtered, deterministically sorted accounts with durable site roles overlaid.
// SR-371-0
func (s *Service) ListAccounts(ctx context.Context, query string, limit, offset int, roles SiteRoleReader) (AccountPage, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var durable map[string]string
	if roles != nil {
		var err error
		durable, err = roles.SiteRoles(ctx)
		if err != nil {
			return AccountPage{}, err
		}
	}
	q := strings.ToLower(strings.TrimSpace(query))
	all := make([]AccountSummary, 0, len(s.accounts))
	for _, acc := range s.accounts {
		if q != "" && !strings.Contains(strings.ToLower(acc.Username), q) && !strings.Contains(strings.ToLower(acc.DisplayName), q) {
			continue
		}
		role := acc.SiteRole
		if dr, ok := durable[acc.ID]; ok {
			role = dr
		}
		all = append(all, AccountSummary{
			ID:          acc.ID,
			Username:    acc.Username,
			DisplayName: acc.DisplayName,
			Enabled:     acc.Enabled,
			SiteRole:    role,
		})
	}
	slices.SortFunc(all, func(a, b AccountSummary) int {
		if c := cmp.Compare(strings.ToLower(a.Username), strings.ToLower(b.Username)); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	total := len(all)
	if offset >= total {
		return AccountPage{Total: total, Limit: limit, Offset: offset}, nil
	}
	end := min(offset+limit, total)
	return AccountPage{Entries: all[offset:end], Total: total, Limit: limit, Offset: offset}, nil
}

// LookupAccount returns one account summary by ID with durable site role overlaid.
// SR-371-0
func (s *Service) LookupAccount(ctx context.Context, accountID string, roles SiteRoleReader) (AccountSummary, bool, error) {
	acc, ok := s.accounts[accountID]
	if !ok {
		return AccountSummary{}, false, nil
	}
	role := acc.SiteRole
	if roles != nil {
		durable, err := roles.SiteRoles(ctx)
		if err != nil {
			return AccountSummary{}, false, err
		}
		if dr, exists := durable[acc.ID]; exists {
			role = dr
		}
	}
	return AccountSummary{
		ID:          acc.ID,
		Username:    acc.Username,
		DisplayName: acc.DisplayName,
		Enabled:     acc.Enabled,
		SiteRole:    role,
	}, true, nil
}
