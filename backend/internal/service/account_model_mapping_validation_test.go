//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestNormalizeAndValidateAccountModelMapping(t *testing.T) {
	tests := []struct {
		name      string
		mapping   any
		reason    string
		violation string
	}{
		{name: "exact and overlapping wildcards are valid", mapping: map[string]any{
			" claude-* ": "claude-sonnet-4-5", "claude-sonnet-4-5": "mapped-exact", "gpt-*": "gpt-5",
		}},
		{name: "empty source", mapping: map[string]any{" ": "target"}, reason: "MODEL_MAPPING_INVALID", violation: "source_required"},
		{name: "empty target", mapping: map[string]any{"source": "  "}, reason: "MODEL_MAPPING_INVALID", violation: "target_required"},
		{name: "source wildcard must be trailing and singular", mapping: map[string]any{"claude**": "target"}, reason: "MODEL_MAPPING_INVALID", violation: "invalid_wildcard"},
		{name: "target wildcard is forbidden", mapping: map[string]any{"source-*": "target-*"}, reason: "MODEL_MAPPING_INVALID", violation: "invalid_wildcard"},
		{name: "target must be a string", mapping: map[string]any{"source": 42}, reason: "MODEL_MAPPING_INVALID", violation: "target_must_be_string"},
		{name: "normalized duplicate source", mapping: map[string]any{"source": "one", " source ": "two"}, reason: "MODEL_MAPPING_CONFLICT", violation: "duplicate_source"},
		{name: "wildcard conflicts with exact whitelist", mapping: map[string]any{"claude-*": "other-model", "claude-sonnet-4-5": "claude-sonnet-4-5"}, reason: "MODEL_MAPPING_CONFLICT", violation: "whitelist_mapping_conflict"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			credentials := map[string]any{"model_mapping": tc.mapping}
			err := NormalizeAndValidateAccountModelMapping(credentials)
			if tc.reason == "" {
				require.NoError(t, err)
				mapping, ok := credentials["model_mapping"].(map[string]any)
				require.True(t, ok)
				require.Equal(t, "claude-sonnet-4-5", mapping["claude-*"], "trimmed source should be canonicalized")
				return
			}
			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
			require.Equal(t, tc.reason, infraerrors.Reason(err))
			appErr := infraerrors.FromError(err)
			require.Equal(t, AccountModelMappingField, appErr.Metadata["field"])
			require.Equal(t, tc.violation, appErr.Metadata["violation"])
		})
	}
}

func TestAccountModelMappingValidationRunsBeforePersistence(t *testing.T) {
	createInputCredentials := map[string]any{
		"model_mapping":    map[string]any{"source-*": "target-*"},
		"header_overrides": map[string]any{"X-Test": "create"},
	}
	createInput := &CreateAccountInput{
		Platform:             PlatformAnthropic,
		Type:                 AccountTypeAPIKey,
		Credentials:          createInputCredentials,
		Extra:                map[string]any{"nested": map[string]any{"created": true}},
		SkipDefaultGroupBind: true,
	}
	createCredentialsBefore := cloneCredentials(createInput.Credentials)
	createExtraBefore := cloneCredentials(createInput.Extra)
	createRepo := &updateAccountOveragesRepoStub{}
	createSvc := &adminServiceImpl{accountRepo: createRepo}
	_, err := createSvc.CreateAccount(context.Background(), createInput)
	require.Error(t, err)
	require.Equal(t, "MODEL_MAPPING_INVALID", infraerrors.Reason(err))
	require.Nil(t, createRepo.created)
	require.Equal(t, createCredentialsBefore, createInput.Credentials)
	require.Equal(t, createExtraBefore, createInput.Extra)

	stored := &Account{
		ID:          17,
		Name:        "stored name",
		Priority:    3,
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "existing", "model_mapping": map[string]any{"old": "old"}, "header_overrides": map[string]any{"X-Test": "stored"}},
		Extra:       map[string]any{"nested": map[string]any{"stored": true}},
	}
	storedBefore := *stored
	storedBefore.Credentials = cloneCredentials(stored.Credentials)
	storedBefore.Extra = cloneCredentials(stored.Extra)
	priority := 99
	updateInput := &UpdateAccountInput{
		Name:     "changed name",
		Priority: &priority,
		Credentials: map[string]any{
			"model_mapping":    map[string]any{"source-*": "target-*"},
			"header_overrides": map[string]any{"X-Test": "update"},
		},
		Extra: map[string]any{"nested": map[string]any{"updated": true}},
	}
	updateCredentialsBefore := cloneCredentials(updateInput.Credentials)
	updateExtraBefore := cloneCredentials(updateInput.Extra)
	updateRepo := &updateAccountCredsRepoStub{account: stored}
	updateSvc := &adminServiceImpl{accountRepo: updateRepo}
	_, err = updateSvc.UpdateAccount(context.Background(), stored.ID, updateInput)
	require.Error(t, err)
	require.Equal(t, "MODEL_MAPPING_INVALID", infraerrors.Reason(err))
	require.Zero(t, updateRepo.updateCalls)
	require.Equal(t, storedBefore.Name, stored.Name)
	require.Equal(t, storedBefore.Priority, stored.Priority)
	require.Equal(t, storedBefore.Credentials, stored.Credentials)
	require.Equal(t, storedBefore.Extra, stored.Extra)
	require.Equal(t, updateCredentialsBefore, updateInput.Credentials)
	require.Equal(t, updateExtraBefore, updateInput.Extra)

	bulkInput := &BulkUpdateAccountsInput{
		AccountIDs: []int64{1, 2},
		Credentials: map[string]any{
			"model_mapping":    map[string]any{"source-*": "target-*"},
			"header_overrides": map[string]any{"X-Test": "bulk"},
		},
		Extra: map[string]any{"openai_auto_reset_credit_state": map[string]any{"nested": true}},
	}
	bulkCredentialsBefore := cloneCredentials(bulkInput.Credentials)
	bulkExtraBefore := cloneCredentials(bulkInput.Extra)
	bulkRepo := &accountRepoStubForBulkUpdate{}
	bulkSvc := &adminServiceImpl{accountRepo: bulkRepo}
	_, err = bulkSvc.BulkUpdateAccounts(context.Background(), bulkInput)
	require.Error(t, err)
	require.Equal(t, "MODEL_MAPPING_INVALID", infraerrors.Reason(err))
	require.Empty(t, bulkRepo.bulkUpdateIDs)
	require.Equal(t, bulkCredentialsBefore, bulkInput.Credentials)
	require.Equal(t, bulkExtraBefore, bulkInput.Extra)
}
