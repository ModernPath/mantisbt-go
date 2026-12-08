package issues

import (
	"errors"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mantisbtmodern.local/pilot/internal/projects"
)

var ErrRevisionForbidden = errors.New("revision view forbidden")

type FormattingProfile struct {
	FormatProfile         string        `json:"format_profile"`
	MarkdownEnabled       bool          `json:"markdown_enabled"`
	AutolinkURLs          bool          `json:"autolink_urls"`
	AutolinkIssues        bool          `json:"autolink_issues"`
	DateFormat            string        `json:"date_format"`
	RevisionViewThreshold projects.Role `json:"revision_view_threshold"`
}

func DefaultFormattingProfile() FormattingProfile {
	return FormattingProfile{
		FormatProfile:         "plain",
		MarkdownEnabled:       false,
		AutolinkURLs:          true,
		AutolinkIssues:        true,
		DateFormat:            "Y-m-d H:i",
		RevisionViewThreshold: projects.Developer,
	}
}

type FieldRevision struct {
	Version    int64      `json:"version"`
	Body       string     `json:"body"`
	ActorID    *string    `json:"actor_id,omitempty"`
	OccurredAt *time.Time `json:"occurred_at,omitempty"`
	Provenance string     `json:"provenance"`
}

type NoteRevision struct {
	Version      int64      `json:"version"`
	ActorID      *string    `json:"actor_id,omitempty"`
	PreviousBody string     `json:"previous_body"`
	Body         string     `json:"body"`
	CreatedAt    *time.Time `json:"created_at,omitempty"`
}

var (
	fmtCodeSpanRe     = regexp.MustCompile("`[^`\\n]+`")
	fmtURLRe          = regexp.MustCompile(`https?://[^\s<>"']+`)
	fmtEmailRe        = regexp.MustCompile(`[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}`)
	fmtIssueRefRe     = regexp.MustCompile(`#([1-9][0-9]{0,8})\b`)
	fmtMdLinkRe       = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	fmtTableSepCellRe = regexp.MustCompile(`^:?-{1,}:?$`)
)

func replaceOutsideAnchors(s string, fn func(string) string) string {
	parts := strings.Split(s, "<a ")
	for idx := range parts {
		if idx == 0 {
			parts[idx] = fn(parts[idx])
		} else if closeIdx := strings.Index(parts[idx], "</a>"); closeIdx >= 0 {
			parts[idx] = parts[idx][:closeIdx+4] + fn(parts[idx][closeIdx+4:])
		}
	}
	return strings.Join(parts, "<a ")
}

func splitPipeCells(line string) []string {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimPrefix(trimmed, "|")
	trimmed = strings.TrimSuffix(trimmed, "|")
	raw := strings.Split(trimmed, "|")
	cells := make([]string, len(raw))
	for i, c := range raw {
		cells[i] = strings.TrimSpace(c)
	}
	return cells
}

func isTableSepLine(line string, expectedCols int) bool {
	if !strings.Contains(line, "|") {
		return false
	}
	cells := splitPipeCells(line)
	if len(cells) != expectedCols || len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		if !fmtTableSepCellRe.MatchString(c) {
			return false
		}
	}
	return true
}

func renderMarkdownLines(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.Contains(line, "|") && i+1 < len(lines) {
			headers := splitPipeCells(line)
			if isTableSepLine(lines[i+1], len(headers)) {
				var b strings.Builder
				b.WriteString(`<table class="table table-nonfluid"><thead><tr>`)
				for _, h := range headers {
					b.WriteString("<th>" + h + "</th>")
				}
				b.WriteString("</tr></thead>")
				j := i + 2
				var bodyRows [][]string
				for j < len(lines) && strings.Contains(lines[j], "|") && strings.TrimSpace(lines[j]) != "" {
					bodyRows = append(bodyRows, splitPipeCells(lines[j]))
					j++
				}
				if len(bodyRows) > 0 {
					b.WriteString("<tbody>")
					for _, row := range bodyRows {
						b.WriteString("<tr>")
						for col := range headers {
							cell := ""
							if col < len(row) {
								cell = row[col]
							}
							b.WriteString("<td>" + cell + "</td>")
						}
						b.WriteString("</tr>")
					}
					b.WriteString("</tbody>")
				}
				b.WriteString("</table>")
				out = append(out, b.String())
				i = j - 1
				continue
			}
		}
		if strings.HasPrefix(line, "### ") {
			out = append(out, "<h3>"+strings.TrimPrefix(line, "### ")+"</h3>")
		} else if strings.HasPrefix(line, "## ") {
			out = append(out, "<h2>"+strings.TrimPrefix(line, "## ")+"</h2>")
		} else if strings.HasPrefix(line, "# ") {
			out = append(out, "<h1>"+strings.TrimPrefix(line, "# ")+"</h1>")
		} else {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// FormatRevisionTime converts t to the given IANA timezone (falling back to UTC)
// and formats it using dateFormat ("Y-m-d H:i" or "Y/m/d H:i"), returning
// "Unavailable" when t is nil.
func FormatRevisionTime(t *time.Time, dateFormat, ianaTZ string) string {
	if t == nil {
		return "Unavailable"
	}
	loc, err := time.LoadLocation(ianaTZ)
	if err != nil || loc == nil {
		loc = time.UTC
	}
	layout := "2006-01-02 15:04"
	if dateFormat == "Y/m/d H:i" {
		layout = "2006/01/02 15:04"
	}
	return t.In(loc).Format(layout)
}

// RenderIssueText renders raw text safely according to the owning project's
// formatting profile, escaping all raw HTML and blocking unsafe link schemes and remote images.
func RenderIssueText(raw string, prof FormattingProfile, canReadIssue func(id int) bool) string {
	escaped := html.EscapeString(raw)

	var codeSpans []string
	escaped = fmtCodeSpanRe.ReplaceAllStringFunc(escaped, func(m string) string {
		token := fmt.Sprintf("\x00CODESPAN_%d\x00", len(codeSpans))
		codeSpans = append(codeSpans, m[1:len(m)-1])
		return token
	})

	if prof.MarkdownEnabled {
		escaped = fmtMdLinkRe.ReplaceAllStringFunc(escaped, func(m string) string {
			sub := fmtMdLinkRe.FindStringSubmatch(m)
			if len(sub) != 3 {
				return m
			}
			label := sub[1]
			dest := html.UnescapeString(sub[2])
			lower := strings.ToLower(strings.TrimSpace(dest))
			if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
				return label
			}
			return fmt.Sprintf(`<a href="%s" rel="noopener noreferrer">%s</a>`, html.EscapeString(dest), label)
		})
		escaped = renderMarkdownLines(escaped)
	}
	if prof.AutolinkURLs {
		escaped = replaceOutsideAnchors(escaped, func(seg string) string {
			return fmtURLRe.ReplaceAllStringFunc(seg, func(u string) string {
				return fmt.Sprintf(`<a href="%s" rel="noopener noreferrer">%s</a>`, u, u)
			})
		})
		escaped = replaceOutsideAnchors(escaped, func(seg string) string {
			return fmtEmailRe.ReplaceAllStringFunc(seg, func(em string) string {
				return fmt.Sprintf(`<a href="mailto:%s">%s</a>`, em, em)
			})
		})
	}
	if prof.AutolinkIssues && canReadIssue != nil {
		escaped = replaceOutsideAnchors(escaped, func(seg string) string {
			return fmtIssueRefRe.ReplaceAllStringFunc(seg, func(m string) string {
				num, err := strconv.Atoi(strings.TrimPrefix(m, "#"))
				if err != nil || !canReadIssue(num) {
					return m
				}
				return fmt.Sprintf(`<a href="/workspace/issues/%d">#%d</a>`, num, num)
			})
		})
	}

	for i, content := range codeSpans {
		token := fmt.Sprintf("\x00CODESPAN_%d\x00", i)
		if prof.MarkdownEnabled {
			escaped = strings.ReplaceAll(escaped, token, "<code>"+content+"</code>")
		} else {
			escaped = strings.ReplaceAll(escaped, token, "`"+content+"`")
		}
	}
	return escaped
}
