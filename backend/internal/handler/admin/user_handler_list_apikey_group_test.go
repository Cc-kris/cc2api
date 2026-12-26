//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// listUsersFilterStub captures ListUsers filters and GetUserAPIKeys calls, delegating the rest to stubAdminService.
type listUsersFilterStub struct {
	service.AdminService
	captured                service.UserListFilters
	capturedAPIKeyUserIDs   []int64
	apiKeysByUserID         map[int64][]service.APIKey
	getAllCalls             int
	getAllByPlatformCalls   int
	getAllIncludingInactive int
	capturedPlatform        string
}

func (s *listUsersFilterStub) ListUsers(_ context.Context, _, _ int, filters service.UserListFilters, _, _ string) ([]service.User, int64, error) {
	s.captured = filters
	return []service.User{}, 0, nil
}

func (s *listUsersFilterStub) GetUserAPIKeys(_ context.Context, userID int64, _, _ int, _, _ string) ([]service.APIKey, int64, error) {
	s.capturedAPIKeyUserIDs = append(s.capturedAPIKeyUserIDs, userID)
	keys := s.apiKeysByUserID[userID]
	return keys, int64(len(keys)), nil
}

func (s *listUsersFilterStub) GetAllGroups(_ context.Context) ([]service.Group, error) {
	s.getAllCalls++
	return []service.Group{{ID: 1, Name: "active-only", Status: service.StatusActive}}, nil
}

func (s *listUsersFilterStub) GetAllGroupsByPlatform(_ context.Context, _ string) ([]service.Group, error) {
	s.getAllByPlatformCalls++
	return []service.Group{{ID: 1, Name: "platform-only", Status: service.StatusActive}}, nil
}

func (s *listUsersFilterStub) GetAllGroupsIncludingInactive(_ context.Context, platform string) ([]service.Group, error) {
	s.getAllIncludingInactive++
	s.capturedPlatform = platform
	all := []service.Group{
		{ID: 1, Name: "active-openai", Platform: service.PlatformOpenAI, Status: service.StatusActive},
		{ID: 2, Name: "disabled-openai", Platform: service.PlatformOpenAI, Status: service.StatusDisabled},
		{ID: 3, Name: "disabled-gemini", Platform: service.PlatformGemini, Status: service.StatusDisabled},
	}
	if platform == "" {
		return all, nil
	}
	var out []service.Group
	for _, g := range all {
		if g.Platform == platform {
			out = append(out, g)
		}
	}
	return out, nil
}

type usageSearchAPIKeyRepoStub struct {
	service.APIKeyRepository
	capturedUserIDs []int64
	keys            []service.APIKey
}

func (s *usageSearchAPIKeyRepoStub) SearchAPIKeys(_ context.Context, userID int64, keyword string, limit int) ([]service.APIKey, error) {
	s.capturedUserIDs = append(s.capturedUserIDs, userID)
	var out []service.APIKey
	for _, k := range s.keys {
		if userID > 0 && k.UserID != userID {
			continue
		}
		out = append(out, k)
	}
	return out, nil
}

func TestAdminUserList_ParsesAPIKeyGroupID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name  string
		query string
		want  int64
	}{
		{"valid id", "?api_key_group_id=42", 42},
		{"missing", "", 0},
		{"zero ignored", "?api_key_group_id=0", 0},
		{"negative ignored", "?api_key_group_id=-3", 0},
		{"non-numeric ignored", "?api_key_group_id=abc", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &listUsersFilterStub{AdminService: newStubAdminService()}
			r := gin.New()
			h := NewUserHandler(stub, nil, nil, nil, nil, nil, nil)
			r.GET("/admin/users", h.List)

			w := httptest.NewRecorder()
			req, _ := http.NewRequest(http.MethodGet, "/admin/users"+tc.query, nil)
			r.ServeHTTP(w, req)

			require.Equal(t, http.StatusOK, w.Code)
			require.Equal(t, tc.want, stub.captured.APIKeyGroupID)
		})
	}
}

func TestAdminGroupGetAll_IncludeInactiveFlag(t *testing.T) {
	gin.SetMode(gin.TestMode)

	stub := &listUsersFilterStub{AdminService: newStubAdminService()}
	h := ProvideGroupHandlerWithConfig(stub, nil, nil, nil, &config.Config{RunMode: config.RunModeStandard})
	r := gin.New()
	r.GET("/admin/groups/all", h.GetAll)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/groups/all?include_inactive=true", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, 1, stub.getAllIncludingInactive)
	require.Equal(t, "", stub.capturedPlatform)
	require.Equal(t, 0, stub.getAllCalls)

	var resp struct {
		Data []struct {
			ID       int64  `json:"id"`
			Platform string `json:"platform"`
			Status   string `json:"status"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 3)
	require.Equal(t, service.StatusDisabled, resp.Data[1].Status)

	// Preserves platform filter when combined with include_inactive=true.
	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/admin/groups/all?include_inactive=true&platform=openai", nil)
	r.ServeHTTP(w2, req2)
	require.Equal(t, http.StatusOK, w2.Code)
	require.Equal(t, 2, stub.getAllIncludingInactive)
	require.Equal(t, service.PlatformOpenAI, stub.capturedPlatform)
	var resp2 struct {
		Data []struct {
			ID       int64  `json:"id"`
			Platform string `json:"platform"`
			Status   string `json:"status"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &resp2))
	require.Len(t, resp2.Data, 2)
	for _, g := range resp2.Data {
		require.Equal(t, service.PlatformOpenAI, g.Platform)
	}
}

func TestAdminUserGetAPIKeys_StrictlyScopedToSelectedUser(t *testing.T) {
	gin.SetMode(gin.TestMode)

	stub := &listUsersFilterStub{
		AdminService: newStubAdminService(),
		apiKeysByUserID: map[int64][]service.APIKey{
			11: {{ID: 101, UserID: 11, Name: "u11-key", Key: "sk-u11", Status: service.StatusActive}},
			22: {{ID: 202, UserID: 22, Name: "u22-key", Key: "sk-u22", Status: service.StatusActive}},
		},
	}
	r := gin.New()
	h := NewUserHandler(stub, nil, nil, nil, nil, nil, nil)
	r.GET("/admin/users/:id/api-keys", h.GetUserAPIKeys)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/users/22/api-keys", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, []int64{22}, stub.capturedAPIKeyUserIDs)

	var resp struct {
		Data struct {
			Items []struct {
				ID     int64  `json:"id"`
				UserID int64  `json:"user_id"`
				Name   string `json:"name"`
			} `json:"items"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Data.Items, 1)
	require.Equal(t, int64(22), resp.Data.Items[0].UserID)
	require.Equal(t, "u22-key", resp.Data.Items[0].Name)
}

func TestAdminUsageSearchAPIKeys_EnforcesUserKeyIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &usageSearchAPIKeyRepoStub{
		keys: []service.APIKey{
			{ID: 1, UserID: 10, Name: "user10-key"},
			{ID: 2, UserID: 20, Name: "user20-key"},
		},
	}
	apiKeySvc := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, &config.Config{})
	h := NewUsageHandler(nil, apiKeySvc, nil, nil)
	r := gin.New()
	r.GET("/admin/usage/search-api-keys", h.SearchAPIKeys)

	t.Run("selected user_id returns only that user's keys", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/admin/usage/search-api-keys?user_id=10", nil)
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)

		var resp struct {
			Data []struct {
				ID     int64 `json:"id"`
				UserID int64 `json:"user_id"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Len(t, resp.Data, 1)
		require.Equal(t, int64(10), resp.Data[0].UserID)
	})

	for _, bad := range []string{"", "0", "-5", "not-a-number"} {
		t.Run("rejects invalid user_id="+bad, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/admin/usage/search-api-keys?user_id="+bad, nil)
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}
