package service

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAICyberTranscriptLookupKeepsMostRecent256Prefixes(t *testing.T) {
	messages := make([]map[string]string, 258)
	for i := range messages {
		messages[i] = map[string]string{"role": "user", "content": fmt.Sprintf("fixture turn %d", i)}
	}
	build := func(n int) []byte {
		body, err := json.Marshal(map[string]any{"messages": messages[:n]})
		require.NoError(t, err)
		return body
	}
	atLimit := deriveOpenAICyberTranscriptBlockKeys(17, build(256))
	require.False(t, atLimit.lookupKeysTruncated)
	require.Len(t, atLimit.lookupKeys, 256)
	pastLimit := deriveOpenAICyberTranscriptBlockKeys(17, build(258))
	require.True(t, pastLimit.lookupKeysTruncated)
	require.Len(t, pastLimit.lookupKeys, 256)
	require.Equal(t, atLimit.lookupKeys[2:], pastLimit.lookupKeys[:254])
	require.NotContains(t, pastLimit.lookupKeys, atLimit.lookupKeys[0])
	require.NotContains(t, pastLimit.lookupKeys, atLimit.lookupKeys[1])
	blockKeys := CyberSessionTranscriptBlockKeys(17, build(258))
	require.Equal(t, []string{pastLimit.lookupKeys[255]}, blockKeys)
}
