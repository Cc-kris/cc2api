package service

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestParsedRequestScalarsDoNotAliasRequestBody(t *testing.T) {
	runParsedRequestScalarMemoryTest(t)
}

func TestGatewayRequestScalarMemoryDoesNotAliasBody(t *testing.T) {
	runParsedRequestScalarMemoryTest(t)
}

func runParsedRequestScalarMemoryTest(t *testing.T) {
	for _, suffix := range []string{"", "[1m]"} {
		t.Run("suffix="+suffix, func(t *testing.T) {
			body := []byte(fmt.Sprintf(
				`{"model":"claude-sonnet-4%s","metadata":{"user_id":"session-123"},"output_config":{"effort":" high "},"speed":"fast","system":"instructions","messages":[{"role":"user","content":"%s"}]}`,
				suffix,
				strings.Repeat("x", 64<<10),
			))
			parsed, err := ParseGatewayRequest(body, domain.PlatformAnthropic)
			require.NoError(t, err)

			currentBody := parsed.Body
			model, userID, effort, speed := parsed.Model, parsed.MetadataUserID, parsed.OutputEffort, parsed.Speed
			parsed.Body = nil

			// Overwriting both the original and normalized buffers must not mutate
			// persistent scalar metadata retained by queued billing work.
			for i := range body {
				body[i] = '!'
			}
			for i := range currentBody {
				currentBody[i] = '!'
			}
			require.Equal(t, "claude-sonnet-4", model)
			require.Equal(t, "session-123", userID)
			require.Equal(t, "high", effort)
			require.Equal(t, "fast", speed)
		})
	}
}
