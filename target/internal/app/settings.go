package app

import (
	"context"
	"errors"
	"strconv"

	reportingstore "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

// ErrInvalidPageSize indicates an out-of-range (outside 1..200) page size.
var ErrInvalidPageSize = errors.New("page size must be between 1 and 200")

// ScopedSetting represents one allowlisted effective setting and its provenance.
// UR-312-0 / SR-374-0
type ScopedSetting struct {
	Key        string
	Value      string
	Provenance string // "default", "site", "project"
}

// ScopedSettingsService composes allowlisted effective settings and page-size overrides.
// SR-374-0 / SR-375-0
type ScopedSettingsService interface {
	ListEffective(ctx context.Context, scope string) ([]ScopedSetting, error)
	UpdateReportingPageSize(ctx context.Context, scope string, pageSize int) error
	RestoreReportingPageSize(ctx context.Context, scope string) error
}

type ScopedSettings struct {
	Store           *reportingstore.SettingsStore
	DefaultPageSize int
}

func (s ScopedSettings) ListEffective(ctx context.Context, scope string) ([]ScopedSetting, error) {
	def := s.DefaultPageSize
	if def <= 0 {
		def = 20
	}
	snap, err := s.Store.ReadEffective(ctx, scope, def)
	if err != nil {
		return nil, err
	}
	return []ScopedSetting{
		{Key: "reporting.page_size", Value: strconv.Itoa(snap.PageSize), Provenance: snap.PageSizeProvenance},
		{Key: "filter.persistent_threshold", Value: strconv.Itoa(int(snap.PersistentThreshold)), Provenance: snap.FilterProvenance},
		{Key: "filter.named_threshold", Value: strconv.Itoa(int(snap.NamedThreshold)), Provenance: snap.FilterProvenance},
		{Key: "filter.summary_threshold", Value: strconv.Itoa(int(snap.SummaryThreshold)), Provenance: snap.FilterProvenance},
		{Key: "filter.export_threshold", Value: strconv.Itoa(int(snap.ExportThreshold)), Provenance: snap.FilterProvenance},
	}, nil
}

func (s ScopedSettings) UpdateReportingPageSize(ctx context.Context, scope string, pageSize int) error {
	if pageSize < 1 || pageSize > 200 {
		return ErrInvalidPageSize
	}
	return s.Store.UpdatePageSize(ctx, scope, pageSize)
}

func (s ScopedSettings) RestoreReportingPageSize(ctx context.Context, scope string) error {
	return s.Store.RestorePageSize(ctx, scope)
}
