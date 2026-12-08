package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ScopedSettingsSnapshot holds Reporting policy values and page-size overrides from one snapshot.
// SR-374-0 / SR-375-0
type ScopedSettingsSnapshot struct {
	PageSize            int
	PageSizeProvenance  string
	PersistentThreshold int16
	NamedThreshold      int16
	SummaryThreshold    int16
	ExportThreshold     int16
	FilterProvenance    string
}

type SettingsStore struct {
	pool *pgxpool.Pool
}

func NewSettings(pool *pgxpool.Pool) *SettingsStore {
	return &SettingsStore{pool: pool}
}

func (s *SettingsStore) ReadEffective(ctx context.Context, scope string, defaultPageSize int) (ScopedSettingsSnapshot, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ScopedSettingsSnapshot{}, err
	}
	defer tx.Rollback(ctx)

	snap := ScopedSettingsSnapshot{
		PageSize:            defaultPageSize,
		PageSizeProvenance:  "default",
		PersistentThreshold: 25,
		NamedThreshold:      25,
		SummaryThreshold:    70,
		ExportThreshold:     25,
		FilterProvenance:    "default",
	}

	rows, err := tx.Query(ctx, `SELECT scope, page_size FROM scoped_reporting_settings WHERE scope IN ('', $1)`, scope)
	if err != nil {
		return ScopedSettingsSnapshot{}, err
	}
	var sitePS, projPS *int
	for rows.Next() {
		var sc string
		var ps int
		if err := rows.Scan(&sc, &ps); err != nil {
			rows.Close()
			return ScopedSettingsSnapshot{}, err
		}
		if sc == scope && scope != "" {
			v := ps
			projPS = &v
		} else if sc == "" {
			v := ps
			sitePS = &v
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return ScopedSettingsSnapshot{}, err
	}
	if projPS != nil {
		snap.PageSize = *projPS
		snap.PageSizeProvenance = "project"
	} else if sitePS != nil {
		snap.PageSize = *sitePS
		snap.PageSizeProvenance = "site"
	}

	frows, err := tx.Query(ctx, `SELECT scope, persistent_threshold, named_threshold, summary_threshold, export_threshold FROM workspace_filter_policies WHERE scope IN ('', $1)`, scope)
	if err != nil {
		return ScopedSettingsSnapshot{}, err
	}
	type fp struct {
		p, n, s, e int16
	}
	var siteFP, projFP *fp
	for frows.Next() {
		var sc string
		var v fp
		if err := frows.Scan(&sc, &v.p, &v.n, &v.s, &v.e); err != nil {
			frows.Close()
			return ScopedSettingsSnapshot{}, err
		}
		if sc == scope && scope != "" {
			cp := v
			projFP = &cp
		} else if sc == "" {
			cp := v
			siteFP = &cp
		}
	}
	frows.Close()
	if err := frows.Err(); err != nil {
		return ScopedSettingsSnapshot{}, err
	}
	if projFP != nil {
		snap.PersistentThreshold, snap.NamedThreshold, snap.SummaryThreshold, snap.ExportThreshold = projFP.p, projFP.n, projFP.s, projFP.e
		snap.FilterProvenance = "project"
	} else if siteFP != nil {
		snap.PersistentThreshold, snap.NamedThreshold, snap.SummaryThreshold, snap.ExportThreshold = siteFP.p, siteFP.n, siteFP.s, siteFP.e
		snap.FilterProvenance = "site"
	}
	return snap, tx.Commit(ctx)
}

func (s *SettingsStore) UpdatePageSize(ctx context.Context, scope string, pageSize int) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO scoped_reporting_settings (scope, page_size)
		VALUES ($1, $2)
		ON CONFLICT (scope) DO UPDATE SET page_size = EXCLUDED.page_size`, scope, pageSize)
	return err
}

func (s *SettingsStore) RestorePageSize(ctx context.Context, scope string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM scoped_reporting_settings WHERE scope = $1`, scope)
	return err
}
