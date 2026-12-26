package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildAdminDuplicateOperationIDIsStableAndScoped(t *testing.T) {
	got := BuildAdminDuplicateOperationID(
		AdminDuplicateOperationResourceAccount,
		"admin:key:17",
		"42",
		"copy-1",
	)

	require.Len(t, got, 64)
	require.Equal(t, got, BuildAdminDuplicateOperationID(
		AdminDuplicateOperationResourceAccount,
		"admin:key:17",
		"42",
		"copy-1",
	))
	require.NotEqual(t, got, BuildAdminDuplicateOperationID(
		AdminDuplicateOperationResourceAccount,
		"admin:key:17",
		"43",
		"copy-1",
	))
	require.NotEqual(t, got, BuildAdminDuplicateOperationID(
		AdminDuplicateOperationResourceChannelMonitor,
		"admin:key:17",
		"42",
		"copy-1",
	))
}
