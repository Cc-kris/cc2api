package service

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpsAccountAuthProjection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		message string
		isAuth  bool
	}{
		{"terminal", http.StatusServiceUnavailable, GrokCredentialUnavailableClientMessage, true},
		{"recovered", http.StatusOK, "recovered upstream", true},
		{"unrelated", http.StatusBadRequest, "invalid request", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stale := 429
			staleText := "earlier inference error"
			const fixture = "synthetic-untrusted-field"
			entry := &OpsInsertErrorLogInput{
				StatusCode: tc.status, ErrorPhase: "request", ErrorMessage: tc.message,
				UpstreamStatusCode: &stale, UpstreamErrorDetail: &staleText,
				UpstreamErrors: []*OpsUpstreamErrorEvent{
					{UpstreamStatusCode: stale, Message: staleText},
					{Platform: PlatformGrok, AccountID: 7, Stage: string(GatewayFailureStageAccountAuth), Reason: fixture, Scope: fixture, Message: fixture},
					{Platform: PlatformGrok, AccountID: 8, Stage: string(GatewayFailureStageAccountAuth),
						Scope: string(GatewayFailureScopeAccount), Reason: string(GrokCredentialReasonMissing),
						UpstreamStatusCode: 401, UpstreamURL: fixture, UpstreamResponseBody: fixture,
						UpstreamRequestID: fixture, Message: fixture, Detail: fixture},
				},
			}
			s := &OpsService{opsRepo: &opsRepoMock{}}
			got, ok, err := s.prepareErrorLogInput(context.Background(), entry)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, tc.status, got.StatusCode)
			if tc.isAuth {
				require.Equal(t, "account_auth", got.ErrorPhase)
				require.Equal(t, "provider", got.ErrorOwner)
				require.Equal(t, "gateway", got.ErrorSource)
				require.Equal(t, int64(8), *got.AccountID)
				require.Equal(t, 0, *got.UpstreamStatusCode)
				require.Nil(t, got.UpstreamErrorDetail)
				require.Equal(t, GrokCredentialUnavailableClientMessage, *got.UpstreamErrorMessage)
				if tc.status < 400 {
					require.Equal(t, "Recovered account authentication failure", got.ErrorMessage)
				}
			} else {
				require.Equal(t, "request", got.ErrorPhase)
				require.Equal(t, stale, *got.UpstreamStatusCode)
			}
			require.NotNil(t, got.UpstreamErrorsJSON)
			require.NotContains(t, *got.UpstreamErrorsJSON, fixture)
			var attempts []OpsUpstreamErrorEvent
			require.NoError(t, json.Unmarshal([]byte(*got.UpstreamErrorsJSON), &attempts))
			require.Len(t, attempts, 3)
			require.Equal(t, stale, attempts[0].UpstreamStatusCode)
			require.Empty(t, attempts[1].Scope)
			require.Empty(t, attempts[1].Reason)
			require.Equal(t, "account", attempts[2].Scope)
			require.Equal(t, string(GrokCredentialReasonMissing), attempts[2].Reason)
			require.Zero(t, attempts[2].UpstreamStatusCode)
		})
	}
}
