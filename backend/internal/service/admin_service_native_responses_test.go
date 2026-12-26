//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestAccountTestNativeResponsesPublicDispatch(t *testing.T) {
	for _, platform := range []string{PlatformKimi, PlatformDeepSeek} {
		for _, protocol := range []string{OpenAIAPIProtocolResponses, OpenAIAPIProtocolAdaptive} {
			t.Run(platform+"/"+protocol, func(t *testing.T) {
				account := kimiResponsesAccount(protocol, map[string]any{
					OpenAIAPIProtocolResponses: "https://responses.example.com/v1",
					OpenAIAPIProtocolChat:      "https://chat.example.com/v1",
				})
				account.Platform = platform
				upstream := &deepSeekProbeUpstream{resp: deepSeekCompletedStream()}
				svc := &AccountTestService{
					accountRepo:  &updateAccountOveragesRepoStub{account: account},
					httpUpstream: upstream,
					cfg:          &config.Config{},
				}
				err := svc.TestAccountConnection(deepSeekResponsesTestContext(), account.ID, "fixture-model", "", "")
				require.NoError(t, err)
				require.Equal(t, 1, upstream.requests)
				require.Equal(t, "https://responses.example.com/v1/responses", upstream.req.URL.String())
			})
		}
	}
}

func TestAdminAccountNativeResponsesCredentialsSurviveCreateAndEdit(t *testing.T) {
	for _, platform := range []string{PlatformKimi, PlatformDeepSeek} {
		for _, protocol := range []string{OpenAIAPIProtocolResponses, OpenAIAPIProtocolAdaptive} {
			t.Run(platform+"/"+protocol, func(t *testing.T) {
				ctx := context.Background()
				credentials := map[string]any{
					"api_key":      "sk-synthetic",
					"api_protocol": protocol,
					"api_base_urls": map[string]any{
						OpenAIAPIProtocolResponses: "https://responses.example.com/v1",
					},
				}
				require.NoError(t, ValidateDomesticOpenAIAccountCredentials(platform, AccountTypeAPIKey, credentials))
				repo := &updateAccountOveragesRepoStub{}
				svc := &adminServiceImpl{accountRepo: repo}
				created, err := svc.CreateAccount(ctx, &CreateAccountInput{
					Name:                 "native-responses",
					Platform:             platform,
					Type:                 AccountTypeAPIKey,
					Credentials:          credentials,
					SkipDefaultGroupBind: true,
				})
				require.NoError(t, err)
				require.Equal(t, credentials, repo.created.Credentials)
				require.True(t, created.UsesNativeResponsesForDomesticProvider())

				repo.account = created
				redactedCredentials := cloneCredentials(created.Credentials)
				delete(redactedCredentials, "api_key")
				baseURLs, ok := redactedCredentials["api_base_urls"].(map[string]any)
				require.True(t, ok, "fixture must store api_base_urls as a string map")
				baseURLs[OpenAIAPIProtocolResponses] = "https://edited.example.com/v1"
				require.NoError(t, ValidateDomesticOpenAIAccountCredentials(platform, AccountTypeAPIKey, redactedCredentials))
				updated, err := svc.UpdateAccount(ctx, created.ID, &UpdateAccountInput{
					Credentials: redactedCredentials,
				})
				require.NoError(t, err)
				require.Equal(t, "sk-synthetic", updated.GetOpenAIApiKey())
				require.Equal(t, protocol, updated.GetOpenAIAPIProtocol())
				require.Equal(t, "https://edited.example.com/v1", updated.GetOpenAIBaseURLForProtocol(OpenAIAPIProtocolResponses))
				require.True(t, updated.UsesNativeResponsesForDomesticProvider())

				updated, err = svc.UpdateAccount(ctx, created.ID, &UpdateAccountInput{Name: "renamed"})
				require.NoError(t, err)
				require.Equal(t, "renamed", updated.Name)
				require.Equal(t, "sk-synthetic", updated.GetOpenAIApiKey())
				require.Equal(t, "https://edited.example.com/v1", updated.GetOpenAIBaseURLForProtocol(OpenAIAPIProtocolResponses))
				require.True(t, updated.UsesNativeResponsesForDomesticProvider())
			})
		}
	}
}
