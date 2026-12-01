package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// grokMediaGroupRepoStub 只实现创建/读取/更新，驱动真实 adminService + 实际 Gin 路由。
type grokMediaGroupRepoStub struct {
	service.GroupRepository
	created *service.Group
	byID    *service.Group
	updated *service.Group
}

func (s *grokMediaGroupRepoStub) Create(_ context.Context, g *service.Group) error {
	s.created = g
	return nil
}

func (s *grokMediaGroupRepoStub) GetByID(_ context.Context, _ int64) (*service.Group, error) {
	if s.byID == nil {
		return nil, nil
	}
	// 返回副本：UpdateGroup 会原地修改分组，测试需要从同一份初始状态出发。
	copied := *s.byID
	return &copied, nil
}

func (s *grokMediaGroupRepoStub) Update(_ context.Context, g *service.Group) error {
	s.updated = g
	return nil
}

func TestAdminGroupCreate_GrokMediaGateDefaultsEnabledOverHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &grokMediaGroupRepoStub{}
	svc := service.NewAdminService(nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h := NewGroupHandler(svc, nil, nil)
	r := gin.New()
	r.POST("/groups", h.Create)
	r.PUT("/groups/:id", h.Update)

	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		return res
	}

	// 旧客户端不发送 allow_image_generation：Grok 分组仍必须启用媒体 gate。
	res := call(http.MethodPost, "/groups", `{"name":"grok-media","platform":"grok","rate_multiplier":1}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.NotNil(t, repo.created)
	require.Equal(t, service.PlatformGrok, repo.created.Platform)
	require.True(t, repo.created.AllowImageGeneration)
	require.Contains(t, res.Body.String(), `"allow_image_generation":true`)
	require.Contains(t, res.Body.String(), `"image_count_billing":false`)

	// 显式 false 同样被 Grok 默认值覆盖。
	res = call(http.MethodPost, "/groups", `{"name":"grok-media-2","platform":"grok","rate_multiplier":1,"allow_image_generation":false}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.True(t, repo.created.AllowImageGeneration)
	require.Contains(t, res.Body.String(), `"allow_image_generation":true`)

	// 非 Grok 平台保留输入。
	res = call(http.MethodPost, "/groups", `{"name":"text","platform":"anthropic","rate_multiplier":1,"allow_image_generation":false}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.False(t, repo.created.AllowImageGeneration)
	require.Contains(t, res.Body.String(), `"allow_image_generation":false`)

	// 更新允许显式关闭，且不会被创建默认值回填。
	repo.byID = &service.Group{ID: 9, Name: "grok-media", Platform: service.PlatformGrok,
		Status: service.StatusActive, AllowImageGeneration: true, RateMultiplier: 1}
	res = call(http.MethodPut, "/groups/9", `{"allow_image_generation":false}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.NotNil(t, repo.updated)
	require.False(t, repo.updated.AllowImageGeneration)
	require.Contains(t, res.Body.String(), `"allow_image_generation":false`)

	repo.updated = nil
	res = call(http.MethodPut, "/groups/9", `{"description":"updated later"}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.NotNil(t, repo.updated)
	require.True(t, repo.updated.AllowImageGeneration, "omitted update must not re-apply the create default")
}
