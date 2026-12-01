//go:build integration

package repository

import (
	"database/sql"
	"fmt"
	"net"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// Verify that a real refused TCP connection is classified as a retryable
// initialization error after lib/pq and database/sql propagate it.
func TestIsTransientDatabaseInitializationErrorRealConnectionRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr, ok := ln.Addr().(*net.TCPAddr)
	require.True(t, ok, "listener address should be *net.TCPAddr")
	require.NoError(t, ln.Close())

	db, err := sql.Open("postgres", fmt.Sprintf("host=127.0.0.1 port=%d user=x dbname=x sslmode=disable connect_timeout=2", addr.Port))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	pingErr := db.PingContext(t.Context())
	require.ErrorIs(t, pingErr, syscall.ECONNREFUSED)
	require.True(t, isTransientDatabaseInitializationError(fmt.Errorf("acquire migrations lock: %w", pingErr)))
}
