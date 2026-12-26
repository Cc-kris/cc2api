//go:build unit

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCodexAccountIndexSharedOrderAndRemoval(t *testing.T) {
	var index codexAccountIndex
	const key = "email:shared@example.invalid"
	add := func(id int64, name string) {
		index.Add(service.Account{ID: id, Name: name, Credentials: map[string]any{"email": "Shared@example.invalid", "access_token": name}})
	}
	check := func(ids ...int64) {
		t.Helper()
		var got []int64
		for _, owner := range index.accountsByKey[key] {
			got = append(got, owner.ID)
		}
		require.Equal(t, ids, got)
	}
	add(3, "old")
	add(2, "second")
	add(1, "third")
	add(3, "new")
	add(3, "new")
	check(3, 2, 1)
	require.Equal(t, "new", index.Find([]string{key}).Name)
	require.Nil(t, index.Find([]string{"access:" + codexTokenFingerprint("old")}))
	index.Add(service.Account{ID: 2})
	check(3, 1)
	require.NotContains(t, index.keysByAccountID, int64(2))
	add(2, "again")
	check(3, 1, 2)
	index.Add(service.Account{ID: 3, Credentials: map[string]any{"email": "other@example.invalid"}})
	check(1, 2)
	require.Equal(t, int64(1), index.Find([]string{key}).ID)
	for _, id := range []int64{1, 2, 3} {
		index.Add(service.Account{ID: id})
	}
	require.Empty(t, index.accountsByKey)
	require.Empty(t, index.keysByAccountID)
}

func codexIndexEntry(index int, team, member, token string) codexImportEntry {
	return codexImportEntry{Index: index, Value: map[string]any{
		"chatgpt_account_id": team, "chatgpt_user_id": member,
		"access_token": token, "refresh_token": "fixture-private-refresh", "sessionToken": "fixture-private-session",
	}}
}

func TestImportCodexSessionsReindexesAndDeduplicatesMembers(t *testing.T) {
	memory := newCodexImportMemoryAdminService([]service.Account{{ID: 31, Credentials: map[string]any{
		"chatgpt_account_id": "old-team", "chatgpt_user_id": "member-a", "access_token": "old-access",
	}}})
	h := AccountHandler{adminService: memory}
	entries := []codexImportEntry{
		codexIndexEntry(1, "team", "member-a", "new-a"),
		codexIndexEntry(2, "team", "member-b", "new-b"),
		codexIndexEntry(3, "team", "member-a", "repeat-a"),
		codexIndexEntry(4, "old-team", "", "old-access"),
	}
	for attempt := 0; attempt < 2; attempt++ {
		result, err := h.importCodexSessions(t.Context(), CodexSessionImportRequest{}, entries)
		require.NoError(t, err)
		require.Zero(t, result.Failed)
		require.Equal(t, 1, result.Skipped)
		require.Equal(t, "skipped", result.Items[2].Action)
		require.Equal(t, int64(31), result.Items[0].AccountID)
		require.Equal(t, int64(100), result.Items[1].AccountID)
		require.Equal(t, int64(101), result.Items[3].AccountID)
		require.Len(t, memory.accounts, 3)
		if attempt == 0 {
			require.Equal(t, 2, result.Created)
		} else {
			require.Zero(t, result.Created)
			require.Equal(t, 3, result.Updated)
		}
	}
}

type codexWriteStub struct {
	*codexImportMemoryAdminService
	failNext bool
	writeErr error
}

func (s *codexWriteStub) CreateAccount(ctx context.Context, input *service.CreateAccountInput) (*service.Account, error) {
	if s.failNext {
		s.failNext = false
		return nil, s.writeErr
	}
	return s.codexImportMemoryAdminService.CreateAccount(ctx, input)
}

func (s *codexWriteStub) UpdateAccount(ctx context.Context, id int64, input *service.UpdateAccountInput) (*service.Account, error) {
	if s.failNext {
		s.failNext = false
		return nil, s.writeErr
	}
	return s.codexImportMemoryAdminService.UpdateAccount(ctx, id, input)
}

func TestImportCodexSessionsWriteFailureAllowsRetry(t *testing.T) {
	for _, action := range []string{"created", "updated"} {
		for _, failure := range []error{nil, errors.New("fixture-private-refresh")} {
			t.Run(action, func(t *testing.T) {
				var initial []service.Account
				if action == "updated" {
					initial = []service.Account{{ID: 42, Credentials: map[string]any{"chatgpt_account_id": "team"}}}
				}
				store := &codexWriteStub{newCodexImportMemoryAdminService(initial), true, failure}
				h := AccountHandler{adminService: store}
				entries := []codexImportEntry{codexIndexEntry(1, "team", "member", "first"), codexIndexEntry(2, "team", "member", "retry")}
				result, err := h.importCodexSessions(t.Context(), CodexSessionImportRequest{}, entries)
				require.NoError(t, err)
				require.Equal(t, 1, result.Failed)
				require.Equal(t, 1, result.Updated+result.Created)
				require.Equal(t, "failed", result.Items[0].Action)
				require.Zero(t, result.Items[0].AccountID)
				require.Equal(t, action, result.Items[1].Action)
				require.Len(t, store.accounts, 1)
				require.Equal(t, "retry", store.accounts[0].GetCredential("access_token"))
			})
		}
	}
}

func TestCodexImportRetryAndLogRedaction(t *testing.T) {
	logs := captureAuditLog(t)
	previous := service.DefaultIdempotencyCoordinator()
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(previous) })
	repo := newMemoryIdempotencyRepoStub()
	cfg := service.DefaultIdempotencyConfig()
	cfg.FailedRetryBackoff = 0
	service.SetDefaultIdempotencyCoordinator(service.NewIdempotencyCoordinator(repo, cfg))
	store := &codexWriteStub{newCodexImportMemoryAdminService(nil), true, errors.New("fixture-private-access")}
	h := AccountHandler{adminService: store}
	router := gin.New()
	router.POST("/import", h.ImportCodexSession)
	content, err := json.Marshal(codexIndexEntry(1, "fixture-private-team", "fixture-private-user", "fixture-private-access").Value)
	require.NoError(t, err)
	body, err := json.Marshal(CodexSessionImportRequest{Content: string(content), Name: "fixture"})
	require.NoError(t, err)
	for i, action := range []string{"failed", "created", "created"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/import", bytes.NewReader(body))
		req.Header.Set("Idempotency-Key", "codex-import-retry")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		require.NotContains(t, w.Body.String(), "fixture-private-")
		var envelope struct {
			Code int                      `json:"code"`
			Data CodexSessionImportResult `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
		require.Len(t, envelope.Data.Items, 1)
		require.Equal(t, action, envelope.Data.Items[0].Action)
		require.Equal(t, i == 2, w.Header().Get("X-Idempotency-Replayed") == "true")
		if i == 0 {
			require.NotZero(t, envelope.Code)
			require.Equal(t, 1, envelope.Data.Failed)
			require.Zero(t, envelope.Data.Updated+envelope.Data.Created)
		} else {
			require.Zero(t, envelope.Code)
		}
	}
	require.Len(t, store.createdAccounts, 1)
	require.Empty(t, store.updatedAccounts)
	require.NotContains(t, logs.String(), "fixture-private-")
}

type codexRefreshStub struct {
	service.OpenAIOAuthClient
	response *openai.TokenResponse
	err      error
}

func (s codexRefreshStub) RefreshTokenWithClientID(context.Context, string, string, string) (*openai.TokenResponse, error) {
	return s.response, s.err
}

func TestCodexRefreshFailureDoesNotReportSuccess(t *testing.T) {
	logs := captureAuditLog(t)
	for _, client := range []codexRefreshStub{
		{err: errors.New("refresh unavailable")}, {}, {response: &openai.TokenResponse{AccessToken: " "}},
		{response: &openai.TokenResponse{AccessToken: "fixture-private-rotated"}},
	} {
		account := service.Account{ID: 7, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Credentials: map[string]any{"refresh_token": "fixture-private-refresh"}}
		store := &codexWriteStub{codexImportMemoryAdminService: newCodexImportMemoryAdminService([]service.Account{account}), failNext: true}
		store.AdminService = newStubAdminService()
		h := AccountHandler{adminService: store, openaiOAuthService: service.NewOpenAIOAuthService(nil, client)}
		updated, _, err := h.refreshSingleAccount(t.Context(), &account)
		require.Error(t, err)
		require.Nil(t, updated)
		require.Empty(t, store.updatedAccounts)
	}
	require.NotContains(t, logs.String(), "fixture-private-")
}
