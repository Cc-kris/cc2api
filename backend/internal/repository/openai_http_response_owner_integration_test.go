//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestV06AC135HTTPResponseOwnerRedisSurvivesServiceRecreation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rdb := testRedis(t) // per-test namespace on the isolated integration Redis
	newGateway := func() *service.OpenAIGatewayService {
		return service.NewOpenAIGatewayService(
			nil, nil, nil, nil, nil, nil, NewGatewayCache(rdb, nil), nil, nil, nil,
			nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		)
	}

	// The same response ID can have different HTTP owners in different groups.
	const responseID = "resp_synthetic_ac135_redis"
	const groupA, groupB int64 = 13501, 13502
	const userA, keyA, userB, keyB int64 = 13511, 13512, 13521, 13522
	writer := newGateway()
	require.NoError(t, writer.BindOpenAIHTTPResponseOwner(ctx, groupA, responseID, userA, keyA))
	require.NoError(t, writer.BindOpenAIHTTPResponseOwner(ctx, groupB, responseID, userB, keyB))

	// The WS account-route namespace must coexist with the HTTP owner records
	// for this exact group and response ID in the same Redis backing store.
	const routeAccountID int64 = 13531
	routeWriter := service.NewOpenAIWSStateStore(NewGatewayCache(rdb, nil))
	require.NoError(t, routeWriter.BindResponseAccount(ctx, groupA, responseID, routeAccountID, time.Minute))

	// A separately constructed service has no local copy of either binding.
	reader := newGateway()
	owned, err := reader.ValidateOpenAIHTTPResponseOwner(ctx, groupA, responseID, userA, keyA)
	require.NoError(t, err)
	require.True(t, owned, "cold service must resolve group A's Redis owner")
	owned, err = reader.ValidateOpenAIHTTPResponseOwner(ctx, groupB, responseID, userB, keyB)
	require.NoError(t, err)
	require.True(t, owned, "cold service must resolve group B's distinct Redis owner")

	routeReader := service.NewOpenAIWSStateStore(NewGatewayCache(rdb, nil))
	accountID, err := routeReader.GetResponseAccount(ctx, groupA, responseID)
	require.NoError(t, err)
	require.Equal(t, routeAccountID, accountID, "the WS route must coexist with the HTTP owner bindings")
}
