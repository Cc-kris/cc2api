//go:build unit

package admin

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Saving settings is a whole-document PUT. A client that sends only the field it
// cares about must not reset everything else: a payload as small as
// `{"risk_control_enabled":true}` used to clear site_name, after which
// getStringOrDefault rendered the empty value as the built-in default and the
// login page silently changed name.

func TestUpdateSettingsPartialPayloadKeepsUnsentKeys(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeySiteName:           "Example Gateway",
		service.SettingKeySiteSubtitle:       "Example Gateway Platform",
		service.SettingKeySMTPHost:           "smtp.example.com",
		service.SettingKeySMTPFrom:           "noreply@example.com",
		service.SettingKeySMTPPassword:       "s3cr3t-smtp-password",
		service.SettingKeyTurnstileEnabled:   "true",
		service.SettingKeyTurnstileSiteKey:   "site-key-123",
		service.SettingKeyTurnstileSecretKey: "s3cr3t-turnstile-key",
	})

	rec := doUpdateSettings(t, h, map[string]any{"risk_control_enabled": true}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Equal(t, "true", repo.values[service.SettingKeyRiskControlEnabled],
		"the field the caller actually sent must be written")

	require.Equal(t, "Example Gateway", repo.values[service.SettingKeySiteName])
	require.Equal(t, "Example Gateway Platform", repo.values[service.SettingKeySiteSubtitle])
	require.Equal(t, "smtp.example.com", repo.values[service.SettingKeySMTPHost])
	require.Equal(t, "noreply@example.com", repo.values[service.SettingKeySMTPFrom])
	require.Equal(t, "s3cr3t-smtp-password", repo.values[service.SettingKeySMTPPassword])
	require.Equal(t, "true", repo.values[service.SettingKeyTurnstileEnabled])
	require.Equal(t, "site-key-123", repo.values[service.SettingKeyTurnstileSiteKey])
	require.Equal(t, "s3cr3t-turnstile-key", repo.values[service.SettingKeyTurnstileSecretKey])
}

// A full or partial payload with explicit zero values keeps whole-document
// semantics for those fields: explicitly sent empty string, false, or 0 are
// deliberate writes, not omissions.
func TestUpdateSettingsFullPayloadStillClearsSentEmptyFields(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeySiteName:            "Example Gateway",
		service.SettingKeyRegistrationEnabled: "true",
		service.SettingKeyDefaultUserRPMLimit: "60",
		service.SettingKeySiteSubtitle:        "Keep Me",
	})

	rec := doUpdateSettings(t, h, map[string]any{
		"site_name":              "",
		"registration_enabled":   false,
		"default_user_rpm_limit": 0,
	}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Equal(t, "", repo.values[service.SettingKeySiteName],
		"an explicitly sent empty string is a deliberate clear, not an omission")
	require.Equal(t, "false", repo.values[service.SettingKeyRegistrationEnabled],
		"an explicitly sent false is a deliberate update, not an omission")
	require.Equal(t, "0", repo.values[service.SettingKeyDefaultUserRPMLimit],
		"an explicitly sent 0 is a deliberate update, not an omission")
	require.Equal(t, "Keep Me", repo.values[service.SettingKeySiteSubtitle],
		"unsent value-typed fields must still be preserved")
}

// smtp_from_email is the one request field whose JSON name differs from its
// setting key; the alias keeps it from being treated as always-omitted.
func TestUpdateSettingsSMTPFromAliasIsWritable(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeySMTPFrom: "old@example.com",
	})

	rec := doUpdateSettings(t, h, map[string]any{"smtp_from_email": "new@example.com"}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Equal(t, "new@example.com", repo.values[service.SettingKeySMTPFrom])
}

// Pointer fields must not be included in the value-typed omission map so that
// dedicated merge and fail-closed normalization (such as forwarded_client_ip_headers
// and api_key_acl_trust_forwarded_ip) keep working, and step-up guards stay intact.
func TestUpdateSettingsPointerFieldsExcludedFromOmissionFilter(t *testing.T) {
	require.NotContains(t, settingKeyByJSONName, "forwarded_client_ip_headers")
	require.NotContains(t, settingKeyByJSONName, "api_key_acl_trust_forwarded_ip")
	require.NotContains(t, settingKeyByJSONName, "step_up_enabled")
	require.Equal(t, service.SettingKeySMTPFrom, settingKeyByJSONName["smtp_from_email"])

	// Step-up guard must still reject enabling step-up in a partial payload without session.
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeySiteName: "Example Gateway",
	})
	rec := doUpdateSettings(t, h, map[string]any{"step_up_enabled": true}, nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Contains(t, rec.Body.String(), "STEP_UP_ENABLE_REQUIRES_TOTP")
	require.Equal(t, "Example Gateway", repo.values[service.SettingKeySiteName])
}

// Partial writes must refresh in-process caches from storage rather than from
// the request struct, which holds zero values for omitted fields.
func TestUpdateSettingsPartialPayloadRefreshesCacheFromStorage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &settingHandlerRepoStub{values: map[string]string{
		service.SettingKeyBackendModeEnabled:   "true",
		service.SettingKeyMinClaudeCodeVersion: "1.2.3",
		service.SettingKeyMaxClaudeCodeVersion: "2.3.4",
		service.SettingKeySiteName:             "Example Gateway",
	}}
	svc := service.NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)

	rec := doUpdateSettings(t, h, map[string]any{"site_subtitle": "Updated Subtitle"}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Equal(t, "Updated Subtitle", repo.values[service.SettingKeySiteSubtitle])
	require.Equal(t, "true", repo.values[service.SettingKeyBackendModeEnabled])
	require.True(t, svc.IsBackendModeEnabled(context.Background()),
		"backend_mode_enabled cache must be refreshed from storage, not zeroed by the omitted request field")
	minVer, maxVer := svc.GetClaudeCodeVersionBounds(context.Background())
	require.Equal(t, "1.2.3", minVer)
	require.Equal(t, "2.3.4", maxVer)
}
