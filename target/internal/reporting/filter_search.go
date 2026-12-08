package reporting

import (
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

type OrdinaryFilter struct {
	Status   string
	Query    string
	Category string
	Severity string
}

type SearchTerm struct {
	Text    string
	Negate  bool
	Alias   int64
	Numeric bool
}

// SR-128-0: the shared workspace query parser decodes names first. This
// function decodes only ordinary filter values after the project guard.
func ParseOrdinaryFilter(fields map[string][]string) (OrdinaryFilter, error) {
	status, err := singleFilterValue(fields["status"])
	if err != nil {
		return OrdinaryFilter{}, err
	}
	switch status {
	case "", "new", "in-progress", "resolved", "closed":
	default:
		return OrdinaryFilter{}, ErrInvalidFilter
	}

	query, err := singleFilterValue(fields["q"])
	if err != nil || utf8.RuneCountInString(query) > 128 {
		return OrdinaryFilter{}, ErrInvalidFilter
	}
	category, err := singleFilterValue(fields["category"])
	if err != nil || utf8.RuneCountInString(category) > 128 {
		return OrdinaryFilter{}, ErrInvalidFilter
	}
	severity, err := singleFilterValue(fields["severity"])
	if err != nil || utf8.RuneCountInString(severity) > 64 {
		return OrdinaryFilter{}, ErrInvalidFilter
	}
	return OrdinaryFilter{
		Status:   status,
		Query:    strings.TrimSpace(query),
		Category: strings.TrimSpace(category),
		Severity: strings.TrimSpace(severity),
	}, nil
}

func singleFilterValue(values []string) (string, error) {
	switch len(values) {
	case 0:
		return "", nil
	case 1:
		return decodeFilterValue(values[0])
	default:
		return "", ErrInvalidFilter
	}
}

func decodeFilterValue(raw string) (string, error) {
	value, err := url.QueryUnescape(raw)
	if err != nil || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return "", ErrInvalidFilter
	}
	return value, nil
}

var (
	legacyTokens = regexp.MustCompile(`-?([^'"\s\x0b]+|"[^"]+"|'[^']+')`)
	legacyNumber = regexp.MustCompile(`^[\s\x0b]*[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?[\s\x0b]*$`)
)

// SR-128-0: follow the pinned PCRE tokenizer and keep the last polarity
// of each exact spelling. Numeric aliases supplement the text comparison.
func LegacySearchTerms(query string) []SearchTerm {
	var terms []SearchTerm
	positions := make(map[string]int)
	for _, token := range legacyTokens.FindAllStringSubmatch(query, -1) {
		text := strings.Trim(token[1], `'"`)
		term := SearchTerm{Text: text, Negate: strings.HasPrefix(token[0], "-")}
		if legacyNumber.MatchString(text) {
			number, _ := strconv.ParseFloat(strings.Trim(text, " \t\n\r\v\f"), 64)
			if number <= math.MaxInt32 && number >= math.MinInt64 {
				term.Alias, term.Numeric = int64(number), true
			}
		}

		position, seen := positions[text]
		if seen {
			terms[position] = term
			continue
		}
		positions[text] = len(terms)
		terms = append(terms, term)
	}
	return terms
}
