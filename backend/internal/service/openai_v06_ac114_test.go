package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestV06AC114ExactTwoCopyArgumentDeduplication(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"object", `{"qty":9007199254740993}{"qty":9007199254740993}`, `{"qty":9007199254740993}`},
		{"array preserves whitespace", " [1,2]\n [1,2]\n", " [1,2]\n"},
		{"empty object", `{}{}`, `{}`},
		{"single", `{}`, ""},
		{"triple", `{}{}{}`, ""},
		{"identical scalars", `truetrue`, ""},
		{"invalid halves", `{"n":}{"n":}`, ""},
		{"different spacing", `{"n":1}{"n": 1}`, ""},
		{"long exact copies", strings.Repeat(`{"text":"`+strings.Repeat("a", 8192)+`"}`, 2), `{"text":"` + strings.Repeat("a", 8192) + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := dedupeRepeatedJSONArgumentString(tc.input)
			require.Equal(t, tc.want != "", changed)
			require.Equal(t, tc.want, got)
		})
	}
}
