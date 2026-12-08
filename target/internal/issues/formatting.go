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
	RevisionViewThreshold projects.Role `json:"revision_view_threshold"`
}

func DefaultFormattingProfile() FormattingProfile {
	return FormattingProfile{
		FormatProfile:         "plain",
		MarkdownEnabled:       false,
		AutolinkURLs:          true,
		AutolinkIssues:        true,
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
	Version      int64     `json:"version"`
	ActorID      string    `json:"actor_id"`
	PreviousBody string    `json:"previous_body"`
	Body         string    `json:"body"`
	CreatedAt    time.Time `json:"created_at"`
}

var (
	fmtURLRe      = regexp.MustCompile(`https?://[^\s<>"']+`)
	fmtIssueRefRe = regexp.MustCompile(`#([1-9][0-9]{0,8})\b`)
	fmtMdLinkRe   = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
)

// RenderIssueText renders raw text safely according to the owning project's
// formatting profile, escaping all raw HTML and blocking unsafe link schemes and remote images.
func RenderIssueText(raw string, prof FormattingProfile, canReadIssue func(id int) bool) string {
	escaped := html.EscapeString(raw)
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
		lines := strings.Split(escaped, "\n")
		for i, line := range lines {
			if strings.HasPrefix(line, "### ") {
				lines[i] = "<h3>" + strings.TrimPrefix(line, "### ") + "</h3>"
			} else if strings.HasPrefix(line, "## ") {
				lines[i] = "<h2>" + strings.TrimPrefix(line, "## ") + "</h2>"
			} else if strings.HasPrefix(line, "# ") {
				lines[i] = "<h1>" + strings.TrimPrefix(line, "# ") + "</h1>"
			}
		}
		escaped = strings.Join(lines, "\n")
	}
	if prof.AutolinkURLs {
		parts := strings.Split(escaped, "<a ")
		for idx := range parts {
			if idx == 0 {
				parts[idx] = fmtURLRe.ReplaceAllStringFunc(parts[idx], func(u string) string {
					return fmt.Sprintf(`<a href="%s" rel="noopener noreferrer">%s</a>`, u, u)
				})
			} else if closeIdx := strings.Index(parts[idx], "</a>"); closeIdx >= 0 {
				head := parts[idx][:closeIdx+4]
				tail := fmtURLRe.ReplaceAllStringFunc(parts[idx][closeIdx+4:], func(u string) string {
					return fmt.Sprintf(`<a href="%s" rel="noopener noreferrer">%s</a>`, u, u)
				})
				parts[idx] = head + tail
			}
		}
		escaped = strings.Join(parts, "<a ")
	}
	if prof.AutolinkIssues && canReadIssue != nil {
		escaped = fmtIssueRefRe.ReplaceAllStringFunc(escaped, func(m string) string {
			num, err := strconv.Atoi(strings.TrimPrefix(m, "#"))
			if err != nil || !canReadIssue(num) {
				return m
			}
			return fmt.Sprintf(`<a href="/workspace/issues/%d">#%d</a>`, num, num)
		})
	}
	return escaped
}
