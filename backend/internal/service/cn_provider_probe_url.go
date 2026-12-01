package service

import (
	"errors"
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

const (
	cnQuotaURLRejected   = "CN_QUOTA_URL_REJECTED"
	cnBalanceURLRejected = "CN_BALANCE_URL_REJECTED"
)

var errCNProbeURLRejected = errors.New("probe target rejected by URL security policy")

// cnValidateProbeURL applies the same operator URL policy as gateway forwarding.
// Do not return parser or validator errors: some include the configured URL,
// which may contain secrets that must not be copied into responses or logs.
func cnValidateProbeURL(cfg *config.Config, raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if cfg == nil || err != nil || parsed.User != nil {
		return "", errCNProbeURLRejected
	}
	policy := cfg.Security.URLAllowlist
	var validated string
	if policy.Enabled {
		validated, err = urlvalidator.ValidateHTTPSURL(raw, urlvalidator.ValidationOptions{
			AllowedHosts:     policy.UpstreamHosts,
			RequireAllowlist: true,
			AllowPrivate:     policy.AllowPrivateHosts,
		})
	} else {
		validated, err = urlvalidator.ValidateURLFormat(raw, policy.AllowInsecureHTTP)
	}
	if err != nil {
		return "", errCNProbeURLRejected
	}
	return validated, nil
}
