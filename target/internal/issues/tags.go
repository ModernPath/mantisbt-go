package issues

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrInvalidTagName   = errors.New("invalid tag name")
	ErrTagDuplicate     = errors.New("duplicate tag")
	ErrTagNotFound      = errors.New("tag not found")
	ErrTagForbidden     = errors.New("tag operation forbidden")
	ErrTagRetired       = errors.New("tag retired")
)

type Tag struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	CreatedBy   string     `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	RetiredAt   *time.Time `json:"retired_at,omitempty"`
	UsageCount  int        `json:"usage_count"`
}

type IssueTag struct {
	AssociationID string    `json:"association_id"`
	TagID         string    `json:"tag_id"`
	Name          string    `json:"name"`
	AttachedBy    string    `json:"attached_by"`
	AttachedAt    time.Time `json:"attached_at"`
	CanDetach     bool      `json:"-"`
}

// NormalizeTagName trims and lowercases a tag name for case-insensitive uniqueness.
func NormalizeTagName(name string) (string, string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > 64 || strings.ContainsAny(trimmed, ",\r\n\t\x00") {
		return "", "", ErrInvalidTagName
	}
	return trimmed, strings.ToLower(trimmed), nil
}
