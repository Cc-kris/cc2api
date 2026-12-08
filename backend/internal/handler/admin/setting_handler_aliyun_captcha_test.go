//go:build unit

package admin

import (
	"bytes"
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

type aliyunCaptchaVerifierStub struct {
	calls int
	err   error
}

func (s *aliyunCaptchaVerifierStub) VerifyCaptcha(_ context.Context, _ service.AliyunCaptchaCredentials, _ string) (*service.AliyunCaptchaVerifyResult, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return &service.AliyunCaptchaVerifyResult{VerifyResult: false}, nil
}

func TestSettingHandlerAliyunCaptchaGetDoesNotLeakSecret(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}}
	repo := &settingHandlerRepoStub{values: map[string]string{
		service.SettingKeyAliyunCaptchaEnabled:         "true",
		service.SettingKeyAliyunCaptchaAccessKeyID:     "LTAI5tTestAccessKeyID",
		service.SettingKeyAliyunCaptchaAccessKeySecret: "super-secret-aliyun-sk",
		service.SettingKeyAliyunCaptchaSceneID:         "scene-abc",
		service.SettingKeyAliyunCaptchaPrefix:          "prefix-xyz",
		service.SettingKeyAliyunCaptchaRegion:          service.AliyunCaptchaRegionSGP,
	}}
	svc := service.NewSettingService(repo, cfg)
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil)
	h.GetSettings(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	body := rec.Body.String()
	require.Contains(t, body, `"aliyun_captcha_enabled":true`)
	require.Contains(t, body, `"aliyun_captcha_access_key_id":"LTAI5tTestAccessKeyID"`)
	require.Contains(t, body, `"aliyun_captcha_access_key_secret_configured":true`)
	require.Contains(t, body, `"aliyun_captcha_scene_id":"scene-abc"`)
	require.Contains(t, body, `"aliyun_captcha_prefix":"prefix-xyz"`)
	require.Contains(t, body, `"aliyun_captcha_region":"sgp"`)
	require.NotContains(t, body, "super-secret-aliyun-sk")
}

func TestSettingHandlerAliyunCaptchaMutualExclusionAndValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}}

	newHandler := func(values map[string]string, verifier service.AliyunCaptchaVerifier) (*SettingHandler, *settingHandlerRepoStub) {
		repo := &settingHandlerRepoStub{values: values}
		svc := service.NewSettingService(repo, cfg)
		h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)
		h.SetAliyunCaptchaService(service.NewAliyunCaptchaService(svc, verifier))
		return h, repo
	}

	doPut := func(h *SettingHandler, payload map[string]any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", bytes.NewReader(raw))
		c.Request.Header.Set("Content-Type", "application/json")
		h.UpdateSettings(c)
		return rec
	}

	t.Run("rejects enabling aliyun with turnstile", func(t *testing.T) {
		h, _ := newHandler(map[string]string{}, &aliyunCaptchaVerifierStub{})
		rec := doPut(h, map[string]any{
			"turnstile_enabled":      true,
			"aliyun_captcha_enabled": true,
		})
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "cannot be enabled at the same time")
	})

	t.Run("rejects enabling aliyun with tencent", func(t *testing.T) {
		h, _ := newHandler(map[string]string{}, &aliyunCaptchaVerifierStub{})
		rec := doPut(h, map[string]any{
			"tencent_captcha_enabled": true,
			"aliyun_captcha_enabled":  true,
		})
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "cannot be enabled at the same time")
	})

	t.Run("preserves existing turnstile on partial payload without captcha fields", func(t *testing.T) {
		h, repo := newHandler(map[string]string{
			service.SettingKeyTurnstileEnabled:   "true",
			service.SettingKeyTurnstileSiteKey:   "site-key",
			service.SettingKeyTurnstileSecretKey: "secret-key",
		}, &aliyunCaptchaVerifierStub{})

		rec := doPut(h, map[string]any{"registration_enabled": true})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "true", repo.values[service.SettingKeyTurnstileEnabled])
		require.NotEqual(t, "true", repo.values[service.SettingKeyAliyunCaptchaEnabled])
		require.Contains(t, rec.Body.String(), `"aliyun_captcha_enabled":false`)
	})

	t.Run("validates credentials on enable and rejects invalid AK/SK", func(t *testing.T) {
		stub := &aliyunCaptchaVerifierStub{
			err: &service.AliyunCaptchaAPIError{Code: "SignatureDoesNotMatch", Message: "bad secret"},
		}
		h, _ := newHandler(map[string]string{}, stub)
		rec := doPut(h, map[string]any{
			"aliyun_captcha_enabled":           true,
			"aliyun_captcha_access_key_id":     "ak-id",
			"aliyun_captcha_access_key_secret": "bad-sk",
			"aliyun_captcha_scene_id":          "scene-1",
			"aliyun_captcha_prefix":            "prefix-1",
			"aliyun_captcha_region":            "sgp",
		})
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "CAPTCHA_INVALID_CREDENTIALS")
		require.Equal(t, 1, stub.calls)
	})

	t.Run("enables aliyun captcha and normalizes unknown region to cn", func(t *testing.T) {
		stub := &aliyunCaptchaVerifierStub{}
		h, repo := newHandler(map[string]string{}, stub)
		rec := doPut(h, map[string]any{
			"aliyun_captcha_enabled":           true,
			"aliyun_captcha_access_key_id":     "ak-id",
			"aliyun_captcha_access_key_secret": "good-sk",
			"aliyun_captcha_scene_id":          "scene-1",
			"aliyun_captcha_prefix":            "prefix-1",
			"aliyun_captcha_region":            "unknown-region",
		})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "true", repo.values[service.SettingKeyAliyunCaptchaEnabled])
		require.Equal(t, service.AliyunCaptchaRegionCN, repo.values[service.SettingKeyAliyunCaptchaRegion])
		require.Equal(t, "good-sk", repo.values[service.SettingKeyAliyunCaptchaAccessKeySecret])
		require.NotContains(t, rec.Body.String(), "good-sk")
		require.Equal(t, 1, stub.calls)
	})

	t.Run("partial payload preserves existing aliyun settings without re-probing credentials", func(t *testing.T) {
		stub := &aliyunCaptchaVerifierStub{}
		h, repo := newHandler(map[string]string{
			service.SettingKeyAliyunCaptchaEnabled:         "true",
			service.SettingKeyAliyunCaptchaAccessKeyID:     "ak-id",
			service.SettingKeyAliyunCaptchaAccessKeySecret: "good-sk",
			service.SettingKeyAliyunCaptchaSceneID:         "scene-1",
			service.SettingKeyAliyunCaptchaPrefix:          "prefix-1",
			service.SettingKeyAliyunCaptchaRegion:          service.AliyunCaptchaRegionSGP,
		}, stub)
		rec := doPut(h, map[string]any{"registration_enabled": true})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "true", repo.values[service.SettingKeyAliyunCaptchaEnabled])
		require.Equal(t, service.AliyunCaptchaRegionSGP, repo.values[service.SettingKeyAliyunCaptchaRegion])
		require.Zero(t, stub.calls)
	})
}
