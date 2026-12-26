//go:build unit

package service

import (
	"errors"
	"net/http"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestNormalizeGroupLocale(t *testing.T) {
	cases := map[string]string{
		"zh-hant-tw": "zh-Hant-TW",
		"EN":         "en",
		"de":         "de",
		"Fr-ca":      "fr-CA",
		"zh-Hant":    "zh-Hant",
		"es-419":     "es-419",
	}
	for in, want := range cases {
		got, ok := NormalizeGroupLocale(in)
		require.True(t, ok, "tag %q should be accepted", in)
		require.Equal(t, want, got, "tag %q", in)
	}
	for _, bad := range []string{"", "e", "zh--TW", "zh-", "x y", "zh-TW-", "123", "pt_br"} {
		_, ok := NormalizeGroupLocale(bad)
		require.False(t, ok, "tag %q should be rejected", bad)
	}
}

func TestNormalizeGroupI18nKeepsTextVerbatim(t *testing.T) {
	in := GroupI18n{
		"zh-hant-tw": {"name": "  分組 名稱 ", "description": "說明"},
		"EN":         {"name": "Group Name"},
	}
	out, err := NormalizeGroupI18n(in)
	require.NoError(t, err)
	require.Equal(t, GroupI18n{
		"zh-Hant-TW": {"name": "  分組 名稱 ", "description": "說明"},
		"en":         {"name": "Group Name"},
	}, out)
	// The input map must not be changed by normalization.
	require.Contains(t, in, "EN")
}

func TestNormalizeGroupI18nWriteCollisionIsBadRequest(t *testing.T) {
	cases := []GroupI18n{
		{"EN": {"name": "A"}, "en": {"name": "B"}},
		{"zh-hant-tw": {"name": "A"}, "zh-Hant-TW": {"name": "B"}},
	}
	for _, in := range cases {
		out, err := NormalizeGroupI18n(in)
		require.Nil(t, out)
		require.Error(t, err)
		var appErr *infraerrors.ApplicationError
		require.True(t, errors.As(err, &appErr), "expected ApplicationError, got %T", err)
		require.EqualValues(t, http.StatusBadRequest, appErr.Code)
		require.Equal(t, "INVALID_GROUP_I18N", appErr.Reason)
	}
}

func TestNormalizeGroupI18nRejectsMalformedKey(t *testing.T) {
	_, err := NormalizeGroupI18n(GroupI18n{"zh--TW": {"name": "A"}})
	var appErr *infraerrors.ApplicationError
	require.True(t, errors.As(err, &appErr))
	require.Equal(t, "INVALID_GROUP_I18N", appErr.Reason)
}

func TestLookupHistoricalCaseCollisionCanonicalWins(t *testing.T) {
	stored := GroupI18n{
		"EN": {"name": "upper"},
		"en": {"name": "canonical"},
	}
	for i := 0; i < 50; i++ {
		name, _ := LocalizeGroupText(stored, "en", "default", "")
		require.Equal(t, "canonical", name)
	}
	storedRegion := GroupI18n{
		"zh-hant-tw": {"name": "lower"},
		"zh-Hant-TW": {"name": "canonical"},
	}
	for i := 0; i < 50; i++ {
		name, _ := LocalizeGroupText(storedRegion, "zh-Hant-TW", "default", "")
		require.Equal(t, "canonical", name)
	}
}

func TestLookupHistoricalCaseCollisionSmallestKeyIsStable(t *testing.T) {
	// Neither key is canonical. "EN" is byte-order smaller than "En", so it wins on every run.
	stored := GroupI18n{
		"En": {"name": "mixed"},
		"EN": {"name": "upper"},
	}
	for i := 0; i < 50; i++ {
		name, _ := LocalizeGroupText(stored, "en", "default", "")
		require.Equal(t, "upper", name)
	}
}

func TestLocalizeGroupTextFallbacks(t *testing.T) {
	stored := GroupI18n{
		"en":      {"name": "English", "description": "EN desc"},
		"zh-Hant": {"name": "繁體"},
	}
	cases := []struct {
		name       string
		accept     string
		wantName   string
		wantDesc   string
		whyComment string
	}{
		{"fr not filled, falls back to default name", "fr", "Default", "Default desc", "AC33: fr user sees default"},
		{"en-US matches the en entry by language prefix", "en-US", "English", "EN desc", "full-language match"},
		{"fr then en picks en when fr has no entry", "fr, en;q=0.5", "English", "EN desc", "q order"},
		{"q value decides order", "fr;q=0.2, en;q=0.9", "English", "EN desc", "q order"},
		{"zh-Hant-TW uses the zh-Hant entry", "zh-Hant-TW", "繁體", "Default desc", "prefix truncation"},
		{"zh-TW has no zh-TW or zh entry, so default", "zh-TW", "Default", "Default desc", "no false prefix"},
		{"wildcard and zero quality are ignored", "*, en;q=0", "Default", "Default desc", "ignored ranges"},
		{"missing header uses default", "", "Default", "Default desc", "no header"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name, desc := LocalizeGroupText(stored, tc.accept, "Default", "Default desc")
			require.Equal(t, tc.wantName, name)
			require.Equal(t, tc.wantDesc, desc)
		})
	}
}

func TestLocalizeGroupTextFillsFieldsPerLanguage(t *testing.T) {
	stored := GroupI18n{
		"en": {"name": "English"},
		"de": {"description": "Beschreibung"},
	}
	name, desc := LocalizeGroupText(stored, "en, de;q=0.8", "Default", "Default desc")
	require.Equal(t, "English", name)
	require.Equal(t, "Beschreibung", desc)
}

// TestGroupI18nFallback is the AC33 scenario: en has a translation, fr does not. The en user sees
// the English name and the fr user sees the default name.
func TestGroupI18nFallback(t *testing.T) {
	stored := GroupI18n{"en": {"name": "English Name"}}
	name, _ := LocalizeGroupText(stored, "en", "Default Name", "Default desc")
	require.Equal(t, "English Name", name)
	name, _ = LocalizeGroupText(stored, "fr", "Default Name", "Default desc")
	require.Equal(t, "Default Name", name)
}
