package web

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"net/http"
	"strings"

	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
	queuestore "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

const csvExportPath = "/workspace/exports/issues.csv"

// CSVExporter streams authorized rows for CSV export.
// SR-361-0
type CSVExporter interface {
	ExportCSV(ctx context.Context, req reporting.Request, emit func([]queuestore.CSVRow) error) error
}

// AttachCSVExporter wires the CSV export reader.
// SR-361-0
func (s *Server) AttachCSVExporter(exp CSVExporter) {
	s.csvExporter = exp
}

func defaultCSVColumns() []reporting.Column {
	return []reporting.Column{
		reporting.ID,
		reporting.Project,
		reporting.Summary,
		reporting.Status,
	}
}

func parseCSVColumns(raw string) []reporting.Column {
	if strings.TrimSpace(raw) == "" {
		return defaultCSVColumns()
	}
	var out []reporting.Column
	seen := make(map[reporting.Column]bool)
	for _, part := range strings.Split(raw, ",") {
		col := reporting.Column(strings.TrimSpace(part))
		switch col {
		case reporting.ID, reporting.Project, reporting.Summary, reporting.Status:
			if !seen[col] {
				seen[col] = true
				out = append(out, col)
			}
		}
	}
	if len(out) == 0 {
		return defaultCSVColumns()
	}
	return out
}

// EscapeCSVFormula prefixes cells starting with '=', '+', '-', or '@' with a single quote
// to prevent spreadsheet formula injection.
// SR-361-0
func EscapeCSVFormula(cell string) string {
	if cell == "" {
		return cell
	}
	switch cell[0] {
	case '=', '+', '-', '@':
		return "'" + cell
	default:
		return cell
	}
}

func csvHeader(col reporting.Column) string {
	switch col {
	case reporting.ID:
		return "ID"
	case reporting.Project:
		return "Project"
	case reporting.Summary:
		return "Summary"
	case reporting.Status:
		return "Status"
	default:
		return string(col)
	}
}

func csvCellValue(row queuestore.CSVRow, col reporting.Column) string {
	switch col {
	case reporting.ID:
		return EscapeCSVFormula(row.ID)
	case reporting.Project:
		return EscapeCSVFormula(row.Project)
	case reporting.Summary:
		return EscapeCSVFormula(row.Summary)
	case reporting.Status:
		return EscapeCSVFormula(row.Status)
	default:
		return ""
	}
}

func (s *Server) handleCSVExportRoute(w http.ResponseWriter, r *http.Request, path string) bool {
	if path != csvExportPath {
		return false
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return true
	}
	_, actorID, ok := s.requireAdminSession(w, r)
	if !ok {
		return true
	}
	if s.csvExporter == nil {
		http.Error(w, "CSV export is unavailable.", http.StatusServiceUnavailable)
		return true
	}
	q := r.URL.Query()
	req := reporting.Request{
		Actor:   actorID,
		Project: strings.TrimSpace(q.Get("project")),
		View:    strings.TrimSpace(q.Get("view")),
		Filter:  strings.TrimSpace(q.Get("filter")),
		Search:  strings.TrimSpace(q.Get("search")),
		Status:  strings.TrimSpace(q.Get("status")),
		Session: requestSession(r),
	}
	if req.View == "temporary" && s.compatibilityFilters != nil {
		if err := s.compatibilityFilters.resolve(&req); err != nil {
			http.Error(w, "Temporary filter unavailable.", http.StatusNotFound)
			return true
		}
	}
	cols := parseCSVColumns(q.Get("columns"))

	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	headers := make([]string, len(cols))
	for i, c := range cols {
		headers[i] = csvHeader(c)
	}
	if err := cw.Write(headers); err != nil {
		http.Error(w, "CSV export failed.", http.StatusInternalServerError)
		return true
	}

	err := s.csvExporter.ExportCSV(r.Context(), req, func(batch []queuestore.CSVRow) error {
		for _, row := range batch {
			record := make([]string, len(cols))
			for i, c := range cols {
				record[i] = csvCellValue(row, c)
			}
			if err := cw.Write(record); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, reporting.ErrExportForbidden):
			http.Error(w, "CSV export is forbidden.", http.StatusForbidden)
		case errors.Is(err, reporting.ErrFilterUnavailable), errors.Is(err, projects.ErrUnavailable):
			http.Error(w, "Project or filter not found.", http.StatusNotFound)
		default:
			http.Error(w, "CSV export is unavailable.", http.StatusServiceUnavailable)
		}
		return true
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		http.Error(w, "CSV export failed.", http.StatusInternalServerError)
		return true
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="issues.csv"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
	return true
}
