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
	switch def.FieldType {
	case "string":
		trimmed := strings.TrimSpace(raw)
		n := utf8.RuneCountInString(trimmed)
		allowEmpty := !def.RequiredOnResolve && !def.RequiredOnClose && (def.MinLength == nil || *def.MinLength == 0)
		if (n == 0 && !allowEmpty) || n > 255 || len(trimmed) > 1020 {
			return "", ErrLifecycleFieldInvalid
		}
		if def.MinLength != nil && (*def.MinLength < 0 || *def.MinLength > 255 || n < *def.MinLength) {
			return "", ErrLifecycleFieldInvalid
		}
		if def.MaxLength != nil && (*def.MaxLength < 1 || *def.MaxLength > 255 || n > *def.MaxLength) {
			return "", ErrLifecycleFieldInvalid
		}
		if def.MinLength != nil && def.MaxLength != nil && *def.MinLength > *def.MaxLength {
			return "", ErrLifecycleFieldUnverified
		}
		return trimmed, nil
	case "integer":
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || strconv.FormatInt(v, 10) != raw {
			return "", ErrLifecycleFieldInvalid
		}
		return raw, nil
	case "enum":
		if len(def.EnumOptions) == 0 {
			return "", ErrLifecycleFieldUnverified
		}
		if !slices.Contains(def.EnumOptions, raw) {
			return "", ErrLifecycleFieldInvalid
		}
		return raw, nil
	default:
		return "", ErrLifecycleFieldUnverified
	}
}
