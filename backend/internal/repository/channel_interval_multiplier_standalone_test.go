//go:build t14acceptance && !integration

package repository

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The standalone entrypoint always creates its own empty Unix-socket cluster.
func t14MigrationDB(t *testing.T) *sql.DB {
	t.Helper()
	for _, binary := range []string{"initdb", "pg_ctl"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("local PostgreSQL binary %s unavailable", binary)
		}
	}
	root, err := os.MkdirTemp("/tmp", "t14pg-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.RemoveAll(root)) })
	data := filepath.Join(root, "data")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	run := func(binary string, args ...string) {
		t.Helper()
		output, err := exec.CommandContext(ctx, binary, args...).CombinedOutput()
		require.NoError(t, err, "%s: %s", binary, output)
	}
	run("initdb", "-D", data, "--auth=trust", "--username=t14_test", "--encoding=UTF8", "--no-locale")
	run("pg_ctl", "-D", data, "-l", filepath.Join(root, "postgres.log"), "-o", "-h '' -k "+root+" -F", "-w", "start")
	t.Cleanup(func() {
		output, err := exec.Command("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop").CombinedOutput()
		require.NoError(t, err, "%s", output)
	})
	db, err := sql.Open("postgres", "host="+root+" user=t14_test dbname=postgres sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}
