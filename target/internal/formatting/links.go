package formatting

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"mantisbtmodern.local/pilot/internal/id"
)

const mailbox = `(?i:[a-z0-9._%+-]+@[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)+)`

var candidates = regexp.MustCompile(`(?i:[a-z][a-z0-9+.-]*://)[^\s<>"'` + "`" + `]+|` + mailbox + `|#[0-9]+`)
var address = regexp.MustCompile(`^` + mailbox + `$`)

type token struct {
	start, end int
	reference  int64
}

func visitTokens(source string, visit func(token) bool) bool {
	for offset := 0; offset < len(source); {
		match := candidates.FindStringIndex(source[offset:])
		if match == nil {
			break
		}
		item := token{start: offset + match[0], end: offset + match[1]}
		offset = item.end
		value := source[item.start:item.end]
		if value[0] == '#' {
			if !referenceBoundary(source, item.start, item.end) {
				continue
			}
			item.reference = parseReference(value[1:])
			if item.reference <= 0 {
				continue
			}
		} else if strings.Contains(value, "://") {
			item.end = item.start + len(trimURL(value))
		}
		if !visit(item) {
			return false
		}
	}
	return true
}

func referenceBoundary(text string, start, end int) bool {
	before, _ := utf8.DecodeLastRuneInString(text[:start])
	after, _ := utf8.DecodeRuneInString(text[end:])
	return !wordRune(before) && !wordRune(after) && before != '#' && before != '/' && before != '\\'
}

func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func trimURL(value string) string {
	value = strings.TrimRight(value, ".,;:!?")
	for _, pair := range []struct{ open, close byte }{{'(', ')'}, {'[', ']'}, {'{', '}'}} {
		unmatched := strings.Count(value, string(pair.close)) - strings.Count(value, string(pair.open))
		for unmatched > 0 && strings.HasSuffix(value, string(pair.close)) {
			value = value[:len(value)-1]
			unmatched--
		}
	}
	return value
}

func (c Context) target(item token, text string) string {
	if item.reference != 0 {
		if c.IssueLinks {
			href := c.References[item.reference]
			if workspaceReference(href) {
				return href
			}
		}
		return ""
	}
	if !c.AutoLinks {
		return ""
	}
	if address.MatchString(text) {
		return mailboxLink(text)
	}
	return externalLink(text)
}

func externalLink(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || strings.Contains(raw, `\`) {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		if parsed.Hostname() != "" && parsed.User == nil {
			return raw
		}
	case "mailto":
		mailbox, err := url.PathUnescape(parsed.Opaque)
		if err == nil && parsed.RawQuery == "" && !parsed.ForceQuery && parsed.Fragment == "" && address.MatchString(mailbox) {
			return mailboxLink(mailbox)
		}
	}
	return ""
}

func mailboxLink(value string) string {
	return "mailto:" + strings.ReplaceAll(value, "%", "%25")
}

func workspaceReference(raw string) bool {
	if !strings.HasPrefix(raw, "/workspace?") || strings.ContainsAny(raw, "#%+\\") {
		return false
	}
	parsed, err := url.ParseRequestURI(raw)
	if err != nil || parsed.Path != "/workspace" || parsed.Host != "" || parsed.Scheme != "" {
		return false
	}
	params, err := url.ParseQuery(parsed.RawQuery)
	if err != nil || len(params["issue"]) != 1 || !id.IsCanonical(params.Get("issue")) {
		return false
	}
	issueURL := "/workspace?issue=" + params.Get("issue")
	if len(params) == 1 {
		return raw == issueURL
	}
	project := params.Get("project")
	return len(params) == 2 && len(params["project"]) == 1 && id.IsCanonical(project) &&
		(raw == issueURL+"&project="+project || raw == "/workspace?project="+project+"&issue="+params.Get("issue"))
}
