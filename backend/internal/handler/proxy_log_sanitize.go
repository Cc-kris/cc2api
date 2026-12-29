package handler

import (
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"go.uber.org/zap"
)

const (
	maxSanitizedProxyNameLen = 128
	redactedProxyNameValue   = "[REDACTED]"
)

var proxyNameCredentialPattern = regexp.MustCompile(`(?i)\b(?:user(?:name)?|pass(?:word|wd)?|pwd|auth|cred(?:ential)?|secret|token|api[_-]?key|cookie)\s*[:=]`)

// appendSanitizedProxyLogFields appends credential-free proxy location fields
// to structured failover/error logs. It extracts and validates only a clean
// hostname/IP (never paths, query strings, fragments, or userinfo) and redacts
// unsafe or credential-bearing proxy names.
func appendSanitizedProxyLogFields(fields []zap.Field, account *service.Account) []zap.Field {
	if account == nil {
		return fields
	}
	if account.Proxy != nil {
		if account.Proxy.ID > 0 {
			fields = append(fields, zap.Int64("proxy_id", account.Proxy.ID))
		} else if account.ProxyID != nil {
			fields = append(fields, zap.Int64p("proxy_id", account.ProxyID))
		}
		if name, ok := sanitizeProxyNameForLog(account.Proxy.Name); ok {
			fields = append(fields, zap.String("proxy_name", name))
		}
		if host, ok := sanitizeProxyHostForLog(account.Proxy.Host); ok {
			fields = append(fields, zap.String("proxy_host", host))
		}
		if account.Proxy.Port > 0 && account.Proxy.Port <= 65535 {
			fields = append(fields, zap.Int("proxy_port", account.Proxy.Port))
		}
		return fields
	}
	if account.ProxyID != nil {
		return append(fields, zap.Int64p("proxy_id", account.ProxyID))
	}
	return fields
}

// sanitizeProxyHostForLog parses raw proxy host input and returns ONLY a
// validated hostname or IP literal. Malformed inputs are rejected so paths,
// query credentials, fragments, or userinfo are never written to logs.
func sanitizeProxyHostForLog(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n\x00") {
		return "", false
	}

	// Fast path: bare IP literal (IPv4 or IPv6, with or without brackets).
	bare := strings.TrimPrefix(strings.TrimSuffix(trimmed, "]"), "[")
	if ip := net.ParseIP(bare); ip != nil && !strings.ContainsAny(trimmed, "/?#@") {
		return ip.String(), true
	}

	// Parse as URL (with or without explicit scheme) to strip scheme, userinfo,
	// port, path, query string, and fragment.
	parseTarget := trimmed
	if !strings.Contains(parseTarget, "://") {
		parseTarget = "http://" + parseTarget
	}
	parsed, err := url.Parse(parseTarget)
	if err != nil || parsed == nil {
		return "", false
	}

	host := strings.TrimSpace(parsed.Hostname())
	if host == "" {
		return "", false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), true
	}
	if !isValidProxyLogHostname(host) {
		return "", false
	}
	return host, true
}

func isValidProxyLogHostname(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	if strings.ContainsAny(host, " \t\r\n/@?#:%\\") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			ch := label[i]
			isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
			if !isAlphaNum && ch != '-' {
				return false
			}
		}
	}
	return true
}

// sanitizeProxyNameForLog preserves ordinary human-readable proxy labels while
// redacting names that embed URLs, userinfo, headers, tokens, or credentials.
func sanitizeProxyNameForLog(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if strings.Contains(trimmed, "://") ||
		strings.ContainsAny(trimmed, "@\r\n\x00") ||
		(strings.Contains(trimmed, "?") && strings.Contains(trimmed, "=")) ||
		proxyNameCredentialPattern.MatchString(trimmed) ||
		service.SanitizeOpsErrorText(trimmed) != trimmed {
		return redactedProxyNameValue, true
	}
	if len(trimmed) > maxSanitizedProxyNameLen {
		return truncateString(trimmed, maxSanitizedProxyNameLen), true
	}
	return trimmed, true
}
