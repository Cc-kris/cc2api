//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGrokRequestCredentialCASRechecksRowAfterConcurrentRefresh(t *testing.T) {
	for _, transient := range []bool{false, true} {
		name := "permanent"
		if transient {
			name = "transient"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			initial := map[string]any{"access_token": "fixture-old", "_token_version": 1}
			account := mustCreateAccount(t, integrationEntClient, &service.Account{
				Name: "ac75-" + name, Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, Credentials: initial,
			})
			t.Cleanup(func() {
				_, err := integrationDB.Exec(`DELETE FROM scheduler_outbox WHERE account_id = $1`, account.ID)
				require.NoError(t, err)
				require.NoError(t, integrationEntClient.Account.DeleteOneID(account.ID).Exec(context.Background()))
			})
			initialJSON, err := json.Marshal(initial)
			require.NoError(t, err)
			snapshot := service.GrokCredentialMutationSnapshot{CredentialsJSON: string(initialJSON)}
			baselineEvents := grokCatalogOutboxCount(t, integrationDB, account.ID)
			rotatedJSON := `{"access_token":"fixture-new","_token_version":2}`

			refresh, err := integrationDB.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer refresh.Rollback()
			var refreshPID int
			require.NoError(t, refresh.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&refreshPID))
			_, err = refresh.ExecContext(ctx, `UPDATE accounts SET credentials = $1::jsonb WHERE id = $2`, rotatedJSON, account.ID)
			require.NoError(t, err)

			writer, err := integrationDB.Conn(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, writer.Close()) })
			var writerPID int
			require.NoError(t, writer.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&writerPID))
			repo := newAccountRepositoryWithSQL(integrationEntClient, writer, nil)
			until := time.Now().UTC().Truncate(time.Second).Add(5 * time.Minute)
			mutate := func(snapshot service.GrokCredentialMutationSnapshot) (bool, error) {
				if transient {
					return repo.SetGrokCredentialTempUnschedulableIfMatch(ctx, account.ID, snapshot, until, string(service.GrokCredentialReasonRefreshTransient))
				}
				return repo.SetGrokCredentialErrorIfMatch(ctx, account.ID, snapshot, string(service.GrokCredentialReasonRevoked))
			}
			type outcome struct {
				applied bool
				err     error
			}
			result := make(chan outcome, 1)
			go func() {
				applied, err := mutate(snapshot)
				result <- outcome{applied, err}
			}()
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				var waiting bool
				err := integrationDB.QueryRowContext(ctx, `SELECT $2::int = ANY(pg_blocking_pids($1))`, writerPID, refreshPID).Scan(&waiting)
				require.NoError(c, err)
				require.True(c, waiting)
			}, 4*time.Second, 20*time.Millisecond)
			require.NoError(t, refresh.Commit())
			select {
			case stale := <-result:
				require.NoError(t, stale.err)
				require.False(t, stale.applied)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			retained, err := repo.GetByID(ctx, account.ID)
			require.NoError(t, err)
			require.True(t, retained.IsSchedulable())
			require.Equal(t, "fixture-new", retained.GetGrokAccessToken())
			require.Equal(t, baselineEvents, grokCatalogOutboxCount(t, integrationDB, account.ID))

			snapshot.CredentialsJSON = rotatedJSON
			applied, err := mutate(snapshot)
			require.NoError(t, err)
			require.True(t, applied)
			applied, err = mutate(snapshot)
			require.NoError(t, err)
			require.False(t, applied, "an already quarantined account is no longer eligible for the mutation")
			stored, err := repo.GetByID(ctx, account.ID)
			require.NoError(t, err)
			require.Equal(t, "fixture-new", stored.GetGrokAccessToken())
			require.False(t, stored.IsSchedulable())
			if transient {
				require.Equal(t, service.StatusActive, stored.Status)
				require.NotNil(t, stored.TempUnschedulableUntil)
				require.True(t, stored.TempUnschedulableUntil.Equal(until))
				require.Equal(t, string(service.GrokCredentialReasonRefreshTransient), stored.TempUnschedulableReason)
			} else {
				require.Equal(t, service.StatusError, stored.Status)
				require.Equal(t, string(service.GrokCredentialReasonRevoked), stored.ErrorMessage)
			}
			require.Equal(t, baselineEvents+1, grokCatalogOutboxCount(t, integrationDB, account.ID))
		})
	}
}
