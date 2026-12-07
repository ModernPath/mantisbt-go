package migration

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// GroupCount is one entity group's outcome against its manifest count.
type GroupCount struct {
	Group     string `json:"group"`
	Manifest  int    `json:"manifest"`
	Loaded    int    `json:"loaded"`
	Held      int    `json:"held"`
	Changed   int    `json:"changed_after_load"`
	NotLoaded int    `json:"not_loaded"`
}

// ExceptionRecord is one recorded exception.
type ExceptionRecord struct {
	Group  string `json:"group"`
	Key    string `json:"key"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// Report counts source rows by outcome. SR-381 c:5011001a
type Report struct {
	SourceInstance string            `json:"source_instance"`
	LastRunStatus  string            `json:"last_run_status"`
	Groups         []GroupCount      `json:"groups"`
	CategoryCopies int               `json:"category_copies"`
	Exceptions     []ExceptionRecord `json:"exceptions"`
}

// BuildReport compares a bundle's manifest with the key map and exceptions.
// A category counts as loaded when its own row or a copy is written.
func BuildReport(ctx context.Context, conn *pgx.Conn, manifest Manifest) (Report, error) {
	instance := manifest.SourceInstance
	stored, err := readKeyMap(ctx, conn, instance)
	if err != nil {
		return Report{}, err
	}
	report := Report{SourceInstance: instance, CategoryCopies: len(stored[GroupCategoryCopy])}
	if err := conn.QueryRow(ctx, `SELECT COALESCE((SELECT status FROM migration_runs WHERE source_instance=$1
		ORDER BY started_at DESC LIMIT 1), '')`, instance).Scan(&report.LastRunStatus); err != nil {
		return Report{}, fmt.Errorf("read the last run: %w", err)
	}
	rows, err := conn.Query(ctx, `SELECT entity_group, source_key, reason, detail FROM migration_exceptions
		WHERE source_instance=$1 ORDER BY entity_group, source_key, reason`, instance)
	if err != nil {
		return Report{}, fmt.Errorf("read exceptions: %w", err)
	}
	held := map[string]map[string]bool{}
	var all []ExceptionRecord
	for rows.Next() {
		var record ExceptionRecord
		if err := rows.Scan(&record.Group, &record.Key, &record.Reason, &record.Detail); err != nil {
			rows.Close()
			return Report{}, err
		}
		all = append(all, record)
		if record.Reason == ReasonChangedAfterLoad {
			continue
		}
		if held[record.Group] == nil {
			held[record.Group] = map[string]bool{}
		}
		held[record.Group][record.Key] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Report{}, err
	}
	copies := map[string][]keyEntry{}
	for copyKey, entry := range stored[GroupCategoryCopy] {
		category, _, _ := strings.Cut(copyKey, "/")
		copies[category] = append(copies[category], entry)
	}
	inManifest := map[string]map[string]bool{}
	for _, group := range Groups {
		expected := manifest.Groups[group]
		count := GroupCount{Group: group, Manifest: expected.Count}
		inManifest[group] = map[string]bool{}
		for _, row := range expected.Rows {
			inManifest[group][row.Key] = true
			entries := []keyEntry{}
			if entry, ok := stored.get(group, row.Key); ok {
				entries = append(entries, entry)
			}
			if group == GroupCategories {
				entries = append(entries, copies[row.Key]...)
			}
			switch {
			case len(entries) > 0 && anyDigestDiffers(entries, row.SHA256):
				count.Changed++
			case len(entries) > 0:
				count.Loaded++
			case held[group][row.Key]:
				count.Held++
			default:
				count.NotLoaded++
			}
		}
		report.Groups = append(report.Groups, count)
	}
	for _, record := range all {
		if inManifest[record.Group][record.Key] {
			report.Exceptions = append(report.Exceptions, record)
		}
	}
	sort.SliceStable(report.Exceptions, func(i, j int) bool {
		return groupIndex(report.Exceptions[i].Group) < groupIndex(report.Exceptions[j].Group)
	})
	return report, nil
}

func anyDigestDiffers(entries []keyEntry, digest string) bool {
	for _, entry := range entries {
		if entry.digest != digest {
			return true
		}
	}
	return false
}

func groupIndex(group string) int {
	for i, candidate := range Groups {
		if candidate == group {
			return i
		}
	}
	return len(Groups)
}

// WriteText prints the report for an operator.
func (r Report) WriteText(out io.Writer) {
	fmt.Fprintf(out, "source instance %s, last run %s\n", r.SourceInstance, r.LastRunStatus)
	fmt.Fprintf(out, "%-14s %8s %8s %8s %8s %10s\n", "group", "manifest", "loaded", "held", "changed", "not loaded")
	for _, group := range r.Groups {
		fmt.Fprintf(out, "%-14s %8d %8d %8d %8d %10d\n", group.Group, group.Manifest, group.Loaded, group.Held, group.Changed, group.NotLoaded)
	}
	fmt.Fprintf(out, "category copies written: %d\n", r.CategoryCopies)
	for _, record := range r.Exceptions {
		fmt.Fprintf(out, "exception %s %s: %s (%s)\n", record.Group, record.Key, record.Reason, record.Detail)
	}
}
