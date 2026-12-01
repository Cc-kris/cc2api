package service

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// GrokSupportsXHighReasoningEffort is shared by the Build catalog and text
// forwarding. Only the undated 4.6 IDs support xhigh; do not resolve bare
// aliases or treat similarly named Build, dated or custom models as 4.6.
func GrokSupportsXHighReasoningEffort(model string) bool {
	switch strings.ToLower(xai.StripGrokProviderPrefix(model)) {
	case "grok-4.6", "grok-4.6-latest":
		return true
	default:
		return false
	}
}

// normalizeGrokHighReasoningEffort changes only the higher effort variants.
// It is applied after routing selects the upstream model, and does not change
// protocol selection or the other reasoning options accepted by that endpoint.
func normalizeGrokHighReasoningEffort(body []byte, model string, paths ...string) ([]byte, error) {
	supportsXHigh := GrokSupportsXHighReasoningEffort(model)
	for _, path := range paths {
		effort := gjson.GetBytes(body, path)
		if effort.Type != gjson.String {
			continue
		}
		value := strings.NewReplacer("-", "", "_", "", " ", "").Replace(strings.ToLower(strings.TrimSpace(effort.Str)))
		var normalized string
		switch value {
		case "xhigh", "extrahigh":
			normalized = "high"
			if supportsXHigh {
				normalized = "xhigh"
			}
		case "max", "ultra":
			normalized = "high"
		default:
			continue
		}
		if normalized == effort.Str {
			continue
		}
		var err error
		body, err = sjson.SetBytes(body, path, normalized)
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}
