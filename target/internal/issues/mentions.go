package issues

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	ErrMonitorForbidden = errors.New("monitor operation forbidden")
)

type IssueMonitor struct {
	ActorID  string `json:"actor_id"`
	Username string `json:"username"`
}

type MentionConfig struct {
	Enabled bool
	Marker  byte
}

func LoadMentionConfig(getenv func(string) string) (MentionConfig, error) {
	cfg := MentionConfig{Enabled: true, Marker: '@'}
	if raw := strings.TrimSpace(getenv("MANTIS_PILOT_MENTIONS_ENABLED")); raw != "" {
		switch strings.ToLower(raw) {
		case "true", "1", "yes":
			cfg.Enabled = true
		case "false", "0", "no":
			cfg.Enabled = false
		default:
			return MentionConfig{}, fmt.Errorf("invalid MANTIS_PILOT_MENTIONS_ENABLED: %q", raw)
		}
	}
	if raw := strings.TrimSpace(getenv("MANTIS_PILOT_MENTION_MARKER")); raw != "" {
		if len(raw) != 1 || (raw[0] != '@' && raw[0] != '!') {
			return MentionConfig{}, fmt.Errorf("invalid MANTIS_PILOT_MENTION_MARKER: %q", raw)
		}
		cfg.Marker = raw[0]
	}
	return cfg, nil
}

type MentionSpan struct {
	Username string
	Start    int
	End      int
}

var (
	mentionURLRe   = regexp.MustCompile(`https?://[^\s<>()]+`)
	mentionEmailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
)

type byteRange struct{ start, end int }

// ExtractMentionSpans parses ASCII @username or configured-marker mentions from
// plain text while skipping completed backtick runs, URLs, emails, and odd-escaped markers.
func ExtractMentionSpans(text string, marker byte) []MentionSpan {
	if marker == 0 {
		marker = '@'
	}
	var protected []byteRange
	// 1. Completed backtick runs (unclosed openers do not swallow following text).
	for i := 0; i < len(text); {
		if text[i] != '`' || hasOddBackslashesBefore(text, i) {
			i++
			continue
		}
		runLen := 1
		for i+runLen < len(text) && text[i+runLen] == '`' {
			runLen++
		}
		// Find matching closer run of exact same length.
		j := i + runLen
		matched := -1
		for j < len(text) {
			if text[j] != '`' || hasOddBackslashesBefore(text, j) {
				j++
				continue
			}
			cLen := 1
			for j+cLen < len(text) && text[j+cLen] == '`' {
				cLen++
			}
			if cLen == runLen {
				matched = j + cLen
				break
			}
			j += cLen
		}
		if matched > 0 {
			protected = append(protected, byteRange{i, matched})
			i = matched
		} else {
			i += runLen
		}
	}
	for _, m := range mentionURLRe.FindAllStringIndex(text, -1) {
		protected = append(protected, byteRange{m[0], m[1]})
	}
	for _, m := range mentionEmailRe.FindAllStringIndex(text, -1) {
		protected = append(protected, byteRange{m[0], m[1]})
	}
	inProtected := func(pos int) bool {
		for _, r := range protected {
			if pos >= r.start && pos < r.end {
				return true
			}
		}
		return false
	}

	var spans []MentionSpan
	for i := 0; i < len(text); i++ {
		if text[i] != marker || inProtected(i) || hasOddBackslashesBefore(text, i) {
			continue
		}
		if i > 0 && isMentionWordChar(text[i-1]) {
			continue
		}
		start := i + 1
		end := start
		for end < len(text) && isMentionIdentChar(text[end]) {
			end++
		}
		if end < len(text) && text[end] == marker {
			continue
		}
		raw := strings.TrimRight(text[start:end], ".,;:!?-")
		if raw == "" || len(raw) > 64 {
			continue
		}
		spans = append(spans, MentionSpan{Username: raw, Start: i, End: start + len(raw)})
	}
	return spans
}

// ExtractMentions returns deduplicated mention usernames in order of first appearance.
func ExtractMentions(text string, marker byte) []string {
	spans := ExtractMentionSpans(text, marker)
	seen := make(map[string]struct{}, len(spans))
	out := make([]string, 0, len(spans))
	for _, s := range spans {
		if _, dup := seen[s.Username]; !dup {
			seen[s.Username] = struct{}{}
			out = append(out, s.Username)
		}
	}
	return out
}

func hasOddBackslashesBefore(text string, pos int) bool {
	cnt := 0
	for k := pos - 1; k >= 0 && text[k] == '\\'; k-- {
		cnt++
	}
	return cnt%2 == 1
}

func isMentionWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-'
}

func isMentionIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-'
}
