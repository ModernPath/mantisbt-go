package projects

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"
)

var (
	// ErrDuplicateMetadata indicates a duplicate category, version, or custom field name in scope.
	ErrDuplicateMetadata = errors.New("duplicate metadata name in scope")
	// ErrMetadataInvalid indicates an empty or overlong (>64 rune) metadata name.
	ErrMetadataInvalid = errors.New("invalid metadata name")
	// ErrMetadataConflict indicates an incompatible custom-field type change or deletion while issue values exist.
	ErrMetadataConflict = errors.New("metadata has stored issue values; retire instead")
)

const maxMetadataNameRunes = 64

// NormalizeMetadataName trims whitespace and enforces 1..64 runes.
func NormalizeMetadataName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || utf8.RuneCountInString(name) > maxMetadataNameRunes {
		return "", ErrMetadataInvalid
	}
	return name, nil
}

type CategoryItem struct {
	ID      string
	Name    string
	Enabled bool
}

type VersionItem struct {
	ID       string
	Name     string
	Released bool
	Retired  bool
}

type CustomFieldItem struct {
	ID        string
	Name      string
	FieldType string
	Retired   bool
	Sequence  int
}

// MetadataService manages project categories, versions, and custom-field links.
// UR-308-0 / SR-370-0
type MetadataService interface {
	ListCategories(ctx context.Context, actorID string, auth SiteAuthority, projectID string, limit, offset int) ([]CategoryItem, error)
	CreateCategory(ctx context.Context, actorID string, auth SiteAuthority, projectID, name string) (CategoryItem, error)
	RenameCategory(ctx context.Context, actorID string, auth SiteAuthority, projectID, categoryID, name string) error
	RetireCategory(ctx context.Context, actorID string, auth SiteAuthority, projectID, categoryID string) error

	ListVersions(ctx context.Context, actorID string, auth SiteAuthority, projectID string, limit, offset int) ([]VersionItem, error)
	CreateVersion(ctx context.Context, actorID string, auth SiteAuthority, projectID, name string, released bool) (VersionItem, error)
	RenameVersion(ctx context.Context, actorID string, auth SiteAuthority, projectID, versionID, name string) error
	RetireVersion(ctx context.Context, actorID string, auth SiteAuthority, projectID, versionID string) error

	ListProjectFields(ctx context.Context, actorID string, auth SiteAuthority, projectID string, limit, offset int) ([]CustomFieldItem, error)
	CreateCustomField(ctx context.Context, actorID string, auth SiteAuthority, name, fieldType string) (CustomFieldItem, error)
	LinkCustomField(ctx context.Context, actorID string, auth SiteAuthority, projectID, fieldID string, sequence int) error
	UnlinkCustomField(ctx context.Context, actorID string, auth SiteAuthority, projectID, fieldID string) error
	UpdateCustomFieldType(ctx context.Context, actorID string, auth SiteAuthority, fieldID, newType string) error
	DeleteCustomField(ctx context.Context, actorID string, auth SiteAuthority, fieldID string) error
	RetireCustomField(ctx context.Context, actorID string, auth SiteAuthority, fieldID string) error
}
