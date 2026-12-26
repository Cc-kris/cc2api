package service

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// GroupI18n maps a BCP 47 locale tag to its translated fields. Each inner map uses the
// keys "name" and "description". Missing values fall back to the group's default name and
// description.
type GroupI18n = map[string]map[string]string

// GroupI18nErrorCode is returned to clients when a submitted i18n object cannot be saved.
const GroupI18nErrorCode = "INVALID_GROUP_I18N"

// NormalizeGroupLocale converts a locale tag to the BCP 47 common form: lowercase language,
// Title-case script, upper-case region, and lowercase for any other subtag.
// "zh-hant-tw" becomes "zh-Hant-TW" and "EN" becomes "en". ok is false when the tag is
// malformed.
func NormalizeGroupLocale(tag string) (normalized string, ok bool) {
	parts := strings.Split(strings.TrimSpace(tag), "-")
	if len(parts) == 0 || !isASCIIAlnum(parts[0]) || !isASCIIAlpha(parts[0]) || len(parts[0]) < 2 || len(parts[0]) > 8 {
		return "", false
	}
	out := make([]string, 0, len(parts))
	out = append(out, strings.ToLower(parts[0]))
	hasScript := false
	hasRegion := false
	for i := 1; i < len(parts); i++ {
		part := parts[i]
		if part == "" || len(part) > 8 || !isASCIIAlnum(part) {
			return "", false
		}
		switch {
		case !hasScript && !hasRegion && len(part) == 4 && isASCIIAlpha(part):
			hasScript = true
			out = append(out, strings.ToUpper(part[:1])+strings.ToLower(part[1:]))
		case !hasRegion && ((len(part) == 2 && isASCIIAlpha(part)) || (len(part) == 3 && isASCIIDigits(part))):
			hasRegion = true
			out = append(out, strings.ToUpper(part))
		default:
			out = append(out, strings.ToLower(part))
		}
	}
	return strings.Join(out, "-"), true
}

// NormalizeGroupI18n returns a copy of in with every locale key in canonical form. Text values
// are kept as submitted. It rejects a malformed locale key, and it rejects two keys that
// normalize to the same locale (for example "EN" and "en"). Both cases return
// INVALID_GROUP_I18N with HTTP 400.
func NormalizeGroupI18n(in GroupI18n) (GroupI18n, error) {
	out := make(GroupI18n, len(in))
	if len(in) == 0 {
		return out, nil
	}
	rawKeys := make([]string, 0, len(in))
	for raw := range in {
		rawKeys = append(rawKeys, raw)
	}
	sort.Strings(rawKeys)
	sourceOf := make(map[string]string, len(in))
	for _, raw := range rawKeys {
		normalized, ok := NormalizeGroupLocale(raw)
		if !ok {
			return nil, groupI18nBadRequest("invalid locale key " + strconv.Quote(raw))
		}
		if prior, dup := sourceOf[normalized]; dup {
			return nil, groupI18nBadRequest("locale keys " + strconv.Quote(prior) + " and " +
				strconv.Quote(raw) + " both normalize to " + strconv.Quote(normalized))
		}
		sourceOf[normalized] = raw
		fields := make(map[string]string, len(in[raw]))
		for k, v := range in[raw] {
			fields[k] = v
		}
		out[normalized] = fields
	}
	return out, nil
}

func groupI18nBadRequest(detail string) error {
	return infraerrors.New(http.StatusBadRequest, GroupI18nErrorCode, "invalid group i18n: "+detail)
}

// groupI18nLookup maps each normalized locale to the stored key that carries its translation.
// Stored keys can collide after normalization when historical data contains a case variant.
// The canonical key wins. Otherwise the byte-order-smallest raw key wins, so the choice does
// not depend on Go's random map iteration.
func groupI18nLookup(stored GroupI18n) map[string]string {
	rawKeys := make([]string, 0, len(stored))
	for raw := range stored {
		rawKeys = append(rawKeys, raw)
	}
	sort.Strings(rawKeys)
	index := make(map[string]string, len(stored))
	for _, raw := range rawKeys {
		normalized, ok := NormalizeGroupLocale(raw)
		if !ok {
			continue
		}
		current, seen := index[normalized]
		if !seen || (raw == normalized && current != normalized) {
			index[normalized] = raw
		}
	}
	return index
}

// lookupGroupI18nEntry finds the translation for one locale. It tries the exact normalized tag
// first. If that fails, it drops the right-most subtag and tries again, so "zh-Hant-TW" can
// use a "zh-Hant" or "zh" entry. The match is by language prefix, not by fallback chain.
func lookupGroupI18nEntry(stored GroupI18n, index map[string]string, locale string) (map[string]string, bool) {
	tag := locale
	for tag != "" {
		if raw, ok := index[tag]; ok {
			return stored[raw], true
		}
		cut := strings.LastIndex(tag, "-")
		if cut < 0 {
			break
		}
		tag = tag[:cut]
	}
	return nil, false
}

// LocalizeGroupText returns the group name and description for an Accept-Language header.
// Ranges are tried in descending q order. Each range fills any field that is still empty
// from its translation. Fields with no translation keep the default values.
func LocalizeGroupText(stored GroupI18n, acceptLanguage, defaultName, defaultDescription string) (string, string) {
	if len(stored) == 0 {
		return defaultName, defaultDescription
	}
	index := groupI18nLookup(stored)
	name, description := "", ""
	for _, locale := range parseAcceptLanguage(acceptLanguage) {
		entry, ok := lookupGroupI18nEntry(stored, index, locale)
		if !ok {
			continue
		}
		if name == "" && entry["name"] != "" {
			name = entry["name"]
		}
		if description == "" && entry["description"] != "" {
			description = entry["description"]
		}
		if name != "" && description != "" {
			break
		}
	}
	if name == "" {
		name = defaultName
	}
	if description == "" {
		description = defaultDescription
	}
	return name, description
}

// parseAcceptLanguage returns the normalized language ranges of an Accept-Language header,
// sorted by quality value. Wildcards, zero-quality ranges, and malformed tags are dropped.
func parseAcceptLanguage(header string) []string {
	type weighted struct {
		tag string
		q   float64
	}
	var items []weighted
	for _, part := range strings.Split(header, ",") {
		tag, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		tag = strings.TrimSpace(tag)
		if tag == "" || tag == "*" {
			continue
		}
		q := 1.0
		if params != "" {
			if key, value, found := strings.Cut(strings.TrimSpace(params), "="); found && strings.TrimSpace(key) == "q" {
				parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if err != nil {
					continue
				}
				q = parsed
			}
		}
		if q <= 0 {
			continue
		}
		normalized, ok := NormalizeGroupLocale(tag)
		if !ok {
			continue
		}
		items = append(items, weighted{tag: normalized, q: q})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].q > items[j].q })
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.tag)
	}
	return out
}

func isASCIIAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return s != ""
}

func isASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

func isASCIIAlnum(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return s != ""
}
