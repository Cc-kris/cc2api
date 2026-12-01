package service

import (
	"strings"
	"testing"
	"unsafe"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// V06-T69 / AC153 audit: strings taken from the request body via gjson or regexp
// submatches alias the body buffer. A session hash or user id that outlives the
// request must not pin the whole body, and must not share memory with it.

func t69AliasesBuffer(s string, buf []byte) bool {
	if len(s) == 0 || len(buf) == 0 {
		return false
	}
	p := uintptr(unsafe.Pointer(unsafe.StringData(s)))
	start := uintptr(unsafe.Pointer(&buf[0]))
	return p >= start && p < start+uintptr(len(buf))
}

func TestParseGatewayRequest_MetadataUserIDAndSessionHashDoNotAliasBody(t *testing.T) {
	const sessionID = "123e4567-e89b-12d3-a456-426614174000"
	userID := "user_" + strings.Repeat("a", 64) + "_account__session_" + sessionID
	body := []byte(`{"model":"claude-sonnet-5-5","metadata":{"user_id":"` + userID +
		`"},"messages":[{"role":"user","content":"` + strings.Repeat("x", 1<<16) + `"}]}`)

	parsed, err := ParseGatewayRequest(body, domain.PlatformAnthropic)
	require.NoError(t, err)
	require.Equal(t, userID, parsed.MetadataUserID)

	hash := (&GatewayService{}).GenerateSessionHash(parsed)
	require.Equal(t, sessionID, hash)

	assert.False(t, t69AliasesBuffer(parsed.MetadataUserID, body),
		"ParsedRequest.MetadataUserID aliases the request body buffer")
	assert.False(t, t69AliasesBuffer(hash, body),
		"GenerateSessionHash result aliases the request body buffer")
}
