package issues

import (
	"errors"
	"strings"
	"unicode"
)

var (
	ErrMonitorForbidden = errors.New("monitor operation forbidden")
)

type IssueMonitor struct {
	ActorID  string `json:"actor_id"`
	Username string `json:"username"`
}

// ExtractMentions parses ASCII @username or configured-marker mentions from plain
// text while skipping email addresses, escaped markers, and backtick code spans.
func ExtractMentions(text string, marker byte) []string {
	if marker == 0 {
		marker = '@'
	}
	var seen = map[string]struct{}{}
	var out []string
	inCode := false
	for i := 0; i < len(text); i++ {
		if text[i] == '`' {
			inCode = !inCode
			continue
		}
		if inCode {
			continue
		}
		if text[i] != marker {
			continue
		}
		// Skip escaped marker (\@user) and email-like preceded by word char (a@b).
		if i > 0 && (text[i-1] == '\\' || isMentionWordChar(text[i-1])) {
			continue
		}
		start := i + 1
		end := start
		for end < len(text) && isMentionIdentChar(text[end]) {
			end++
		}
		candidate := strings.TrimRight(text[start:end], ".,;:!?")
		if candidate == "" || len(candidate) > 64 {
			continue
		}
		if _, dup := seen[candidate]; !dup {
			seen[candidate] = struct{}{}
			out = append(out, candidate)
		}
	}
	return out
}

func isMentionWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-'
}

func isMentionIdentChar(b byte) bool {
	r := rune(b)
	return unicode.IsLetter(r) || unicode.IsDigit(r) || b == '_' || b == '.' || b == '-'
}
