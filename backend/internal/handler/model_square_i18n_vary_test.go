//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type acceptLanguageRecordingStub struct {
	modelSquareHandlerServiceStub
	acceptLanguage string
}

func (s *acceptLanguageRecordingStub) ListGroups(_ context.Context, userID int64, acceptLanguage string) (*service.ModelSquareGroupsResult, error) {
	s.acceptLanguage = acceptLanguage
	return s.groupsResult, s.err
}

func TestModelSquareListGroupsVaryKeepsOriginAndAddsAcceptLanguage(t *testing.T) {
	stub := &acceptLanguageRecordingStub{}
	stub.groupsResult = &service.ModelSquareGroupsResult{}
	h := &ModelSquareHandler{service: stub, settings: modelSquareSettingsStub{enabled: true}}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.CORS(config.CORSConfig{AllowedOrigins: []string{"https://app.example.com"}}))
	r.GET("/api/v1/model-square/groups", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 42})
		h.ListGroups(c)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/model-square/groups", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Accept-Language", "fr-FR, en;q=0.8")
	recorder := httptest.NewRecorder()
	r.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "fr-FR, en;q=0.8", stub.acceptLanguage)
	require.ElementsMatch(t, []string{"Origin", "Accept-Language"}, recorder.Header().Values("Vary"))
	require.Equal(t, "https://app.example.com", recorder.Header().Get("Access-Control-Allow-Origin"))
}
