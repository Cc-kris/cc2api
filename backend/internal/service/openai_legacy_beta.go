package service

import (
	"net/http"
	"strings"
)

const openAILegacyResponsesBeta = "responses=experimental"

// stripOpenAILegacyResponsesBetaHeader removes only the legacy Responses token.
// Other beta tokens and their original order remain intact; an empty result
// removes the header instead of sending an empty value.
func stripOpenAILegacyResponsesBetaHeader(headers http.Header) {
	if headers == nil {
		return
	}
	values := headers.Values("OpenAI-Beta")
	if len(values) == 0 {
		return
	}
	filtered := make([]string, 0, len(values))
	for _, value := range values {
		parts := strings.Split(value, ",")
		kept := make([]string, 0, len(parts))
		for _, part := range parts {
			token := strings.TrimSpace(part)
			if token == "" || strings.EqualFold(token, openAILegacyResponsesBeta) {
				continue
			}
			kept = append(kept, token)
		}
		if len(kept) > 0 {
			filtered = append(filtered, strings.Join(kept, ","))
		}
	}
	headers.Del("OpenAI-Beta")
	for _, value := range filtered {
		headers.Add("OpenAI-Beta", value)
	}
}
