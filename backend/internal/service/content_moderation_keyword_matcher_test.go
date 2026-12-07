package service

import (
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContentModerationKeywordMatcherMatchesLegacyBehavior(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		keywords []string
	}{
		{
			name:     "miss",
			text:     "clean prompt without sensitive words",
			keywords: []string{"secret", "token"},
		},
		{
			name:     "case_insensitive",
			text:     "Please leak SECRET-TOKEN now",
			keywords: []string{"secret-token"},
		},
		{
			name:     "configured_order_wins",
			text:     "beta appears before alpha in the text",
			keywords: []string{"alpha", "beta"},
		},
		{
			name:     "overlap_uses_configured_order",
			text:     "xxabcyy",
			keywords: []string{"bc", "abc", "ab"},
		},
		{
			name:     "unicode",
			text:     "这里包含敏感词测试以及第二关键词",
			keywords: []string{"第二关键词", "敏感词"},
		},
		{
			name:     "duplicates",
			text:     "foo bar baz",
			keywords: []string{"Bar", "bar", "baz"},
		},
		{
			name:     "empty_entries",
			text:     "hello world",
			keywords: []string{"", "world", ""},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantKeyword, wantHit := matchBlockedKeyword(tc.text, tc.keywords)
			gotKeyword, gotHit := newContentModerationKeywordMatcher(tc.keywords).Match(tc.text)
			require.Equal(t, wantHit, gotHit)
			require.Equal(t, wantKeyword, gotKeyword)
		})
	}
}

func TestContentModerationKeywordMatcherRandomizedParity(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	alphabet := []rune("abABc12中测")
	randString := func(minLen, maxLen int) string {
		n := minLen + rng.Intn(maxLen-minLen+1)
		buf := make([]rune, n)
		for i := range buf {
			buf[i] = alphabet[rng.Intn(len(alphabet))]
		}
		return string(buf)
	}

	for iter := 0; iter < 150; iter++ {
		kwCount := rng.Intn(12)
		keywords := make([]string, kwCount)
		for i := range keywords {
			if rng.Intn(8) == 0 {
				keywords[i] = ""
				continue
			}
			keywords[i] = randString(1, 5)
		}
		matcher := newContentModerationKeywordMatcher(keywords)
		for j := 0; j < 10; j++ {
			text := randString(0, 24)
			wantKW, wantHit := matchBlockedKeyword(text, keywords)
			gotKW, gotHit := matcher.Match(text)
			require.Equal(t, wantHit, gotHit, "text=%q keywords=%v", text, keywords)
			require.Equal(t, wantKW, gotKW, "text=%q keywords=%v", text, keywords)
		}
	}
}
