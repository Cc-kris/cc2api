//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestAC165CreateOpenAIGroupFastFlagsDefaultOff(t *testing.T) {
	repo := &groupRepoStubForAdmin{}
	svc := &adminServiceImpl{groupRepo: repo}
	_, err := svc.CreateGroup(context.Background(), &CreateGroupInput{
		Name: "ac165-fast-default", Platform: PlatformOpenAI, RateMultiplier: 1,
	})
	require.NoError(t, err)
	require.NotNil(t, repo.created)
	require.False(t, repo.created.ForceOpenAIFast)
	require.False(t, repo.created.FreeOpenAIFast)
}

func TestAC165OpenAIGroupForcesFastFollowsExplicitFlag(t *testing.T) {
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

	off := v07T34FastGroup(9, PlatformOpenAI)
	off.ForceOpenAIFast = false
	require.False(t, openAIGroupForcesFast(context.WithValue(context.Background(), ctxkey.Group, off), account))
	require.False(t, openAIGroupForcesFast(context.Background(), account))

	on := v07T34FastGroup(9, PlatformOpenAI)
	require.True(t, openAIGroupForcesFast(context.WithValue(context.Background(), ctxkey.Group, on), account))
}
