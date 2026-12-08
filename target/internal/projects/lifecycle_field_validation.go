package projects

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	ErrLifecycleFieldInvalid    = errors.New("invalid lifecycle field value")
	ErrLifecycleFieldUnverified = errors.New("lifecycle field policy unverified")
)

type LifecycleFieldDef struct {
	ID                string   `json:"id"`
	ProjectID         string   `json:"project_id"`
	FieldKey          string   `json:"field_key"`
	Label             string   `json:"label"`
	FieldType         string   `json:"field_type"`
	RequiredOnResolve bool     `json:"required_on_resolve"`
	RequiredOnClose   bool     `json:"required_on_close"`
	MinLength         *int     `json:"min_length,omitempty"`
	MaxLength         *int     `json:"max_length,omitempty"`
	EnumOptions       []string `json:"enum_options,omitempty"`
	ReadThreshold     Role     `json:"read_threshold"`
	WriteThreshold    Role     `json:"write_threshold"`
	PolicyVerified    bool     `json:"policy_verified"`
}

// ValidateLifecycleFieldValue validates raw input against a verified string,
// canonical signed integer, or static enum field definition.
func ValidateLifecycleFieldValue(def LifecycleFieldDef, raw string) (string, error) {
	if !def.PolicyVerified {
		return "", ErrLifecycleFieldUnverified
	}
	if !utf8.ValidString(raw) {
		return "", ErrLifecycleFieldInvalid
	}
	trimmed := strings.TrimSpace(raw)
	switch def.FieldType {
	case "string":
		n := utf8.RuneCountInString(trimmed)
		if n == 0 {
			return "", ErrLifecycleFieldInvalid
		}
		if def.MinLength != nil && n < *def.MinLength {
			return "", ErrLifecycleFieldInvalid
		}
		if def.MaxLength != nil && n > *def.MaxLength {
			return "", ErrLifecycleFieldInvalid
		}
		return trimmed, nil
	case "integer":
		v, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil || strconv.FormatInt(v, 10) != trimmed {
			return "", ErrLifecycleFieldInvalid
		}
		return trimmed, nil
	case "enum":
		if !slices.Contains(def.EnumOptions, trimmed) {
			return "", ErrLifecycleFieldInvalid
		}
		return trimmed, nil
	default:
		return "", ErrLifecycleFieldUnverified
	}
}
