//go:build unit

package handler

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestNormalizeOpsPersistentUserAgent(t *testing.T) {
	raw := "  " + string([]byte{0xff, 0xfe}) + strings.Repeat("中", 200) + "  "
	got := normalizeOpsPersistentUserAgent(raw)
	require.True(t, utf8.ValidString(got))
	require.LessOrEqual(t, len(got), opsErrorLogMaxUserAgentBytes)
	require.NotEmpty(t, got)
	require.False(t, strings.HasPrefix(got, " "))
}
