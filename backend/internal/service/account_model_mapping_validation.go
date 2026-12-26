package service

import (
	"strings"
	"unicode"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const AccountModelMappingField = "credentials.model_mapping"

func accountModelMappingError(reason, violation string) error {
	return infraerrors.BadRequest(reason, "Invalid account model mapping").WithMetadata(map[string]string{
		"field":     AccountModelMappingField,
		"violation": violation,
	})
}

func AccountModelMappingDuplicateSourceError() error {
	return accountModelMappingError("MODEL_MAPPING_CONFLICT", "duplicate_source")
}

// NormalizeAndValidateAccountModelMapping validates and canonicalizes the
// account mapping object before it is persisted. Exact and wildcard rules may
// overlap because runtime resolution gives exact and longer patterns priority.
func NormalizeAndValidateAccountModelMapping(credentials map[string]any) error {
	if credentials == nil {
		return nil
	}
	raw, exists := credentials["model_mapping"]
	if !exists {
		return nil
	}

	var entries map[string]any
	switch mapping := raw.(type) {
	case map[string]any:
		entries = mapping
	case map[string]string:
		entries = make(map[string]any, len(mapping))
		for source, target := range mapping {
			entries[source] = target
		}
	default:
		return accountModelMappingError("MODEL_MAPPING_INVALID", "mapping_must_be_object")
	}

	canonical := make(map[string]any, len(entries))
	identitySources := make([]string, 0)
	wildcardEntries := make([]modelMappingValidationEntry, 0)
	for rawSource, rawTarget := range entries {
		source := strings.TrimSpace(rawSource)
		targetValue, ok := rawTarget.(string)
		if !ok {
			return accountModelMappingError("MODEL_MAPPING_INVALID", "target_must_be_string")
		}
		target := strings.TrimSpace(targetValue)
		if source == "" {
			return accountModelMappingError("MODEL_MAPPING_INVALID", "source_required")
		}
		if target == "" {
			return accountModelMappingError("MODEL_MAPPING_INVALID", "target_required")
		}
		if hasControlCharacter(source) || hasControlCharacter(target) {
			return accountModelMappingError("MODEL_MAPPING_INVALID", "control_character_not_allowed")
		}
		if !validAccountModelMappingSource(source) || strings.Contains(target, "*") {
			return accountModelMappingError("MODEL_MAPPING_INVALID", "invalid_wildcard")
		}
		if _, duplicate := canonical[source]; duplicate {
			return accountModelMappingError("MODEL_MAPPING_CONFLICT", "duplicate_source")
		}
		canonical[source] = target
		if source == target {
			identitySources = append(identitySources, source)
		}
		if strings.HasSuffix(source, "*") {
			wildcardEntries = append(wildcardEntries, modelMappingValidationEntry{source: source, target: target})
		}
	}

	for _, identitySource := range identitySources {
		for _, wildcard := range wildcardEntries {
			if wildcard.target != wildcard.source && accountModelMappingMatches(wildcard.source, identitySource) {
				return accountModelMappingError("MODEL_MAPPING_CONFLICT", "whitelist_mapping_conflict")
			}
		}
	}

	credentials["model_mapping"] = canonical
	return nil
}

type modelMappingValidationEntry struct {
	source string
	target string
}

func validAccountModelMappingSource(source string) bool {
	star := strings.IndexByte(source, '*')
	if star < 0 {
		return true
	}
	return star == len(source)-1 && strings.LastIndexByte(source, '*') == star
}

func accountModelMappingMatches(pattern, model string) bool {
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(model, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == model
}

func hasControlCharacter(value string) bool {
	return strings.IndexFunc(value, unicode.IsControl) >= 0
}
