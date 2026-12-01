package handler

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// ac87MultipartEdit builds an images/edits multipart body with one file part per
// upload field name and an optional mask file part.
func ac87MultipartEdit(t *testing.T, uploadFields int, withMask bool) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	require.NoError(t, w.WriteField("model", "grok-imagine-image"))
	require.NoError(t, w.WriteField("prompt", "edit"))
	file := func(field, name string) {
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, field, name))
		h.Set("Content-Type", "image/png")
		pw, err := w.CreatePart(h)
		require.NoError(t, err)
		_, err = pw.Write([]byte("\x89PNG-fixture"))
		require.NoError(t, err)
	}
	for i := 0; i < uploadFields; i++ {
		file("image[]", fmt.Sprintf("src-%d.png", i))
	}
	if withMask {
		file("mask", "mask.png")
	}
	require.NoError(t, w.Close())
	return w.FormDataContentType(), buf.Bytes()
}

// TestGrokImagesEditRejectsFourSourceImagesWithoutUpstreamEgress drives the full
// handler and asserts that a fourth source image yields HTTP 400 with zero
// upstream dispatches and zero task or billing writes.
func TestGrokImagesEditRejectsFourSourceImagesWithoutUpstreamEgress(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		origin  = "https://image-edit-fixture.invalid"
		groupID = int64(8700)
		keyID   = int64(8701)
		userID  = int64(8702)
		acctID  = int64(8703)
	)
	jsonBody := `{"model":"grok-imagine-image","prompt":"edit","images":[{"url":"https://input-fixture.invalid/1.png"},{"url":"https://input-fixture.invalid/2.png"},{"url":"https://input-fixture.invalid/3.png"},{"url":"https://input-fixture.invalid/4.png"}]}`
	multipartCT, multipartBody := ac87MultipartEdit(t, 4, true)

	for _, tc := range []struct {
		name, contentType string
		body              []byte
	}{
		{"json four images", "application/json", []byte(jsonBody)},
		{"multipart four uploads plus mask", multipartCT, multipartBody},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gid := groupID
			accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
				ID: acctID, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{gid}, Priority: 1,
				Credentials: map[string]any{"api_key": "fixture-video-key", "base_url": origin},
			}}}
			rec := httptest.NewRecorder()
			repo := &ac57VideoBindingRepo{streamBillingUsageLogRepo: &streamBillingUsageLogRepo{}, bind: func(int64, int64, *int64, string, int64, service.GrokVideoBillingSnapshot) {
				t.Fatal("a rejected edit must not bind a task")
			}}
			var dispatches int
			upstream := ac57VideoUpstream(func(*http.Request, string, int64, int) (*http.Response, error) {
				dispatches++
				t.Error("a rejected edit must not reach the upstream")
				return nil, fmt.Errorf("synthetic upstream must not be called")
			})
			cfg := &config.Config{RunMode: config.RunModeSimple}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			cache := &concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			}
			concurrency := service.NewConcurrencyService(cache)
			gateway := service.NewOpenAIGatewayService(accounts, repo, nil, nil, nil, nil, nil, cfg, nil, concurrency,
				service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
			h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)
			router := gin.New()
			router.POST("/v1/images/edits", func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
					ID: keyID, GroupID: &gid, Group: &service.Group{ID: gid, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true},
					User: &service.User{ID: userID, Status: service.StatusActive},
				})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID, Concurrency: 1})
				h.GrokImages(c)
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/images/edits", bytes.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "Image edits accept at most 3 source images")
			require.Zero(t, dispatches, "no upstream dispatch for a rejected edit")
			require.Zero(t, repo.binds, "no task binding for a rejected edit")
		})
	}
}
