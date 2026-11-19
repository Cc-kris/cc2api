package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// V06-AC135: same-user cross-key continuation is allowed, different-user
// continuation is rejected. Uses an in-memory state store (nil cache) and
// synthetic IDs only.
func TestValidateOpenAIHTTPResponseOwner_SameUserCrossKeyAllowedDifferentUserRejected(t *testing.T) {
	ctx := context.Background()
	const (
		groupID    = int64(1)
		responseID = "resp_synthetic_ac135"
		ownerUser  = int64(101)
		ownerKey   = int64(201)
		sameUser   = int64(101)
		otherKey   = int64(202)
		otherUser  = int64(102)
	)
	svc := &OpenAIGatewayService{openaiWSStateStore: NewOpenAIWSStateStore(nil)}

	require.NoError(t, svc.BindOpenAIHTTPResponseOwner(ctx, groupID, responseID, ownerUser, ownerKey))

	owned, err := svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, responseID, sameUser, otherKey)
	require.NoError(t, err)
	require.True(t, owned, "same user with a different API key must continue")

	owned, err = svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, responseID, otherUser, ownerKey)
	require.NoError(t, err)
	require.False(t, owned, "different user must be rejected even with the bound API key")

	owned, err = svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, "resp_synthetic_unknown_ac135", sameUser, ownerKey)
	require.NoError(t, err)
	require.False(t, owned, "unknown response ID must not be authorized")
}
