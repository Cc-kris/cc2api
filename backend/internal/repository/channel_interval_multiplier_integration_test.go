//go:build integration

package repository

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
)

func t14MigrationDB(t *testing.T) *sql.DB {
	t.Helper()
	require.NotNil(t, integrationDB, "T14 requires the integration database fixture")
	_, db := isolatedSuiteDB(t)
	return db
}
