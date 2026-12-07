//go:build unit

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUserRepository_EmailBlacklist_EmptyInputsShortCircuit(t *testing.T) {
	repo := &userRepository{}
	var _ service.UserEmailBlacklistRepository = repo

	users, err := repo.ListActiveUsersByEmailAliasProbeKeys(context.Background(), nil)
	require.NoError(t, err)
	require.Empty(t, users)

	disabled, err := repo.BatchDisableUsers(context.Background(), nil)
	require.NoError(t, err)
	require.Empty(t, disabled)
}

func TestUserRepository_EmailBlacklist_MissingDependenciesReturnError(t *testing.T) {
	repo := &userRepository{}

	_, err := repo.ListActiveUsersByEmailAliasProbeKeys(context.Background(), []string{"ab@gmailcom"})
	require.Error(t, err)

	_, err = repo.BatchDisableUsers(context.Background(), []int64{1})
	require.Error(t, err)
}
