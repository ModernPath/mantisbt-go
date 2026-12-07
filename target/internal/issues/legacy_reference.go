package issues

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

var ErrInvalidLegacyReference = errors.New("invalid legacy issue reference")

const maxLegacyReferenceRunes = 512

type IssueLocation struct {
	IssueID, ProjectID string
}

// LegacyReferenceNumber reads the first ASCII digit group as the positive
// integer alias used by the legacy_issue_id column.
func LegacyReferenceNumber(reference string) (int32, error) {
	if !utf8.ValidString(reference) || strings.ContainsRune(reference, 0) ||
		utf8.RuneCountInString(reference) > maxLegacyReferenceRunes {
		return 0, ErrInvalidLegacyReference
	}
	start := strings.IndexFunc(reference, func(r rune) bool { return r >= '0' && r <= '9' })
	if start < 0 {
		return 0, ErrInvalidLegacyReference
	}
	end := start
	for end < len(reference) && reference[end] >= '0' && reference[end] <= '9' {
		end++
	}
	spelling := strings.TrimLeft(reference[start:end], "0")
	number, err := strconv.ParseUint(spelling, 10, 31)
	if err != nil || number == 0 {
		return 0, ErrIssueUnavailable
	}
	return int32(number), nil
}
