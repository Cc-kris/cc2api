package service

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"golang.org/x/net/http/httpguts"
)

const (
	modelPreviewTimeout   = 15 * time.Second
	modelPreviewBodyLimit = 2 << 20
)

// ModelPreviewInput deliberately excludes saved account IDs, arbitrary credentials
// and header overrides. Mapping is accepted but never used as a fallback catalog.
type ModelPreviewInput struct {
	Platform     string            `json:"platform"`
	Type         string            `json:"type"`
	BaseURL      string            `json:"base_url"`
	APIKey       string            `json:"api_key"`
	ModelMapping map[string]string `json:"model_mapping"`
	ProxyID      *int64            `json:"proxy_id"`
}

type ModelPreviewProxyReader interface {
	GetProxy(context.Context, int64) (*Proxy, error)
}

// PreviewUpstreamModels uses only the live listing path. In particular, it must
// not invoke saved sync, which can persist observations and return mapped IDs.
func (s *AccountTestService) PreviewUpstreamModels(ctx context.Context, in ModelPreviewInput, proxies ModelPreviewProxyReader) (*UpstreamModelCatalog, error) {
	return s.previewUpstreamModels(ctx, in, proxies, modelPreviewNetwork{
		lookup:    net.DefaultResolver.LookupIPAddr,
		roundTrip: (*http.Transport).RoundTrip,
	})
}

func (s *AccountTestService) previewUpstreamModels(ctx context.Context, in ModelPreviewInput, proxies ModelPreviewProxyReader, network modelPreviewNetwork) (*UpstreamModelCatalog, error) {
	ctx, cancel := context.WithTimeout(ctx, modelPreviewTimeout)
	defer cancel()
	if in.Type != AccountTypeAPIKey {
		return nil, newUpstreamModelSyncUnsupportedError("Model preview requires type apikey", nil)
	}
	switch in.Platform {
	case PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok:
	default:
		return nil, newUpstreamModelSyncUnsupportedError("Unsupported platform for model preview", nil)
	}
	key := strings.TrimSpace(in.APIKey)
	if key == "" || !httpguts.ValidHeaderFieldValue(in.APIKey) {
		return nil, newUpstreamModelSyncConfigError("A valid api_key is required", nil)
	}
	if s == nil || s.cfg == nil {
		return nil, newUpstreamModelSyncConfigError("Model preview is not configured", nil)
	}
	var base *url.URL
	if in.BaseURL != "" {
		var err error
		base, err = url.Parse(in.BaseURL)
		if err != nil || strings.Contains(in.BaseURL, "#") || !validModelPreviewURL(base) {
			return nil, newUpstreamModelSyncConfigError("Invalid model preview base_url", nil)
		}
	}
	if in.Platform == PlatformAntigravity && (base == nil || !strings.HasSuffix(strings.TrimRight(base.EscapedPath(), "/"), "/antigravity") ||
		strings.HasSuffix(strings.ToLower(base.Hostname()), "cloudcode-pa.googleapis.com")) {
		return nil, newUpstreamModelSyncConfigError("Antigravity requires a compatible gateway ending in /antigravity", nil)
	}
	account := &Account{Platform: in.Platform, Type: in.Type, Credentials: map[string]any{
		"api_key": key, "base_url": in.BaseURL, "model_mapping": in.ModelMapping,
	}}
	req, err := s.buildUpstreamModelsRequest(ctx, account)
	if err != nil || !validModelPreviewURL(req.URL) || (base != nil && !strings.EqualFold(base.Host, req.URL.Host)) {
		return nil, newUpstreamModelSyncConfigError("Invalid or disallowed model preview URL", nil)
	}
	var proxy *Proxy
	if in.ProxyID != nil {
		if *in.ProxyID <= 0 || proxies == nil {
			return nil, newUpstreamModelSyncConfigError("Invalid proxy_id", nil)
		}
		proxy, err = proxies.GetProxy(ctx, *in.ProxyID)
		if err != nil || proxy == nil || !proxy.IsActive() || (proxy.ExpiresAt != nil && !proxy.ExpiresAt.After(time.Now())) {
			return nil, newUpstreamModelSyncConfigError("Preview proxy is unavailable", nil)
		}
	}
	resp, err := network.get(req, proxy, in.Platform == PlatformAntigravity)
	if err != nil {
		return nil, err
	}
	models, body, _, err := readUpstreamModelList(account, req, resp, modelPreviewBodyLimit)
	// Some gateways send an error alongside a data array with HTTP 200.
	if gjson.GetBytes(body, "error").Type != gjson.Null {
		return nil, newUpstreamModelSyncUpstreamError("Upstream model preview failed", nil)
	}
	if errors.Is(err, errGrokCatalogEmpty) {
		// An explicitly empty array is a valid preview, unlike a malformed
		// envelope, an upstream error object or a list of unusable IDs.
		if entries, parseErr := extractUpstreamModelRawEntries(body); parseErr == nil && entries != nil && len(entries) == 0 {
			return &UpstreamModelCatalog{Models: []string{}}, nil
		}
	}
	if err != nil {
		return nil, err
	}
	secrets := []string{key}
	if proxy != nil && proxy.Username != "" {
		secrets = append(secrets, proxy.Username, proxy.Password, base64.StdEncoding.EncodeToString([]byte(proxy.Username+":"+proxy.Password)))
	}
	ids := make([]string, 0, len(models))
	for _, id := range models {
		if !grokCatalogSafeID(nil, id) {
			continue
		}
		reflected := false
		for _, secret := range secrets {
			if secret != "" && strings.Contains(id, secret) {
				reflected = true
				break
			}
		}
		if !reflected {
			ids = append(ids, id)
		}
	}
	return &UpstreamModelCatalog{Models: ids}, nil
}
