//go:build unit

package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// V06-T37 AC108 scope, part 1: on one unchanged wire the permission gate and
// the image-billing decision come from a single classification pass. Upstream
// 92edda2f6e expressed this by reusing one IsImageGenerationIntent result for
// both decisions. The fork splits permission from billing so a passive
// capability advertisement bills without rejecting, but keeps the one pass.
func TestV06T37AC108SameWireSharesOneClassificationWithUpstreamReuse(t *testing.T) {
	for _, tc := range []struct {
		name  string
		model string
		body  string
	}{
		{name: "image model", model: "gpt-5", body: `{"model":"gpt-image-2"}`},
		{name: "explicit tool model", model: "gpt-5", body: `{"model":"gpt-5","tools":[{"type":"image_generation","model":"gpt-image-2"}]}`},
		{name: "explicit namespace choice", model: "gpt-5", body: `{"model":"gpt-5","tool_choice":{"type":"namespace","name":"image_gen"}}`},
		{name: "passive tool declaration", model: "gpt-5", body: `{"model":"gpt-5","tools":[{"type":"image_generation"}]}`},
		{name: "passive additional tools", model: "gpt-5", body: `{"model":"gpt-5","input":[{"type":"additional_tools","tools":[{"type":"image_generation"},{"type":"function","name":"keep"}]}]}`},
		{name: "large body explicit tool", model: "gpt-5", body: `{"input":[{"content":"` + strings.Repeat("a", 2<<20) + `"}],"model":"gpt-5","tools":[{"type":"image_generation","model":"gpt-image-2"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(tc.body)
			permission, billing := openAIPassthroughImageIntent(tc.model, body, true)

			// The shared pass must not change either standalone decision.
			require.Equal(t, IsImageGenerationPermissionIntent(openAIResponsesEndpoint, tc.model, body), permission)
			require.Equal(t, IsImageGenerationIntent(openAIResponsesEndpoint, tc.model, body), billing)

			// Without a passive-only signal, permission and billing are the same
			// boolean, exactly the upstream single-reuse contract.
			if permission == billing {
				require.Equal(t, IsImageGenerationIntent(openAIResponsesEndpoint, tc.model, body), permission)
			}
		})
	}
}

// V06-T37 AC108 scope, part 2: a duplicate key makes the pre-rewrite wire and
// the decoded object used to serialize the outbound body disagree. GJSON keeps
// the first duplicate key, encoding/json keeps the last. Reusing the raw
// decision would let an image request through, so the rewritten body must be
// classified again. That second pass is a different wire, not a rescan of the
// same one.
func TestV06T37AC108DuplicateKeysRequireFinalBodyClassification(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{
			name: "duplicate model keeps last after rewrite",
			body: `{"model":"gpt-5.4","model":"gpt-image-2","input":"hello","tools":[{"type":"image_generation"},{"type":"function","name":"keep"}]}`,
		},
		{
			name: "duplicate tool choice keeps last after rewrite",
			body: `{"model":"gpt-5.4","tool_choice":"auto","tool_choice":{"type":"namespace","name":"image_gen"},"input":"hello","tools":[{"type":"image_generation"},{"type":"function","name":"keep"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)

			rawPermission, rawBilling := openAIPassthroughImageIntent("gpt-5.4", raw, true)
			require.False(t, rawPermission, "the first duplicate key is a plain text request")
			require.True(t, rawBilling)

			rewritten, decoded, err := stripOpenAIImageGenerationToolDeclarationsWithMap(raw)
			require.NoError(t, err)
			require.NotNil(t, decoded)
			require.NotEqual(t, string(raw), string(rewritten), "the strip path must produce a new wire")

			finalPermission := openAIImageIntentAfterStrip("gpt-5.4", decoded)
			require.True(t, finalPermission, "the decoded last key makes the outbound body an image request")
			require.NotEqual(t, rawPermission, finalPermission, "the raw decision cannot be reused")

			// Rescanning the rewritten wire agrees with the decoded-field view:
			// both classify the final body, which is a different wire.
			rescanPermission, rescanBilling := openAIPassthroughImageIntent("gpt-5.4", rewritten, true)
			require.Equal(t, finalPermission, rescanPermission)
			require.True(t, rescanBilling)
		})
	}
}

// V06-T37 AC108 scope, part 3: with unique keys the strip path also produces a
// new wire, but here it removes the only billing signal. Recording this keeps
// the "same request only once" claim scoped to the unchanged wire instead of
// counting the deliberate post-rewrite classification as a duplicate scan.
func TestV06T37AC108StripRewriteClassifiesANewWire(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{name: "top-level image tool", body: `{"tools":[{"type":"image_generation"}],"input":"hello"}`},
		{name: "image namespace with function tool", body: `{"tools":[{"type":"namespace","name":"image_gen"},{"type":"function","name":"f"}]}`},
		{name: "additional tools image only", body: `{"input":[{"type":"additional_tools","tools":[{"type":"image_generation"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)
			rawPermission, rawBilling := openAIPassthroughImageIntent("gpt-5", raw, true)
			require.False(t, rawPermission)
			require.True(t, rawBilling)

			rewritten, decoded, err := stripOpenAIImageGenerationToolDeclarationsWithMap(raw)
			require.NoError(t, err)
			require.NotNil(t, decoded)
			require.NotEqual(t, string(raw), string(rewritten))

			require.False(t, openAIImageIntentAfterStrip("gpt-5", decoded))
			rescanPermission, rescanBilling := openAIPassthroughImageIntent("gpt-5", rewritten, true)
			require.False(t, rescanPermission)
			require.False(t, rescanBilling)
		})
	}
}
