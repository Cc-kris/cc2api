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
	redactedProxyNameValue       = "[REDACTED]"
	maxSanitizedProxyLogFieldLen = 256
)

var proxyLogEmbeddedURLPattern = regexp.MustCompile(`(?i)\b(?:https?|wss?|socks[45]h?)://(?:\[[^\s,"'<>\]\)]+\]|[^\s,"'<>\]\)])+`)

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
	name := service.SanitizeProxyNameForLog(raw)
	if name == "" {
		return "", false
	}
	return name, true
}

// sanitizeProxyErrorForLog strips credentials, userinfo, query secrets,
// embedded proxy/upstream URLs, and configured proxy auth values from an error
// before logging it on proxy-sensitive paths (V12-R43).
func sanitizeProxyErrorForLog(err error, account *service.Account) string {
	if err == nil {
		return ""
	}
	return sanitizeProxySensitiveTextForLog(err.Error(), account, maxSanitizedProxyLogFieldLen)
}

// sanitizeWSCloseReasonForLog redacts peer-supplied WS close reasons before
// structured logging or Ops persistence (V12-R43).
func sanitizeWSCloseReasonForLog(reason string, account *service.Account) string {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" || trimmed == "-" {
		return "-"
	}
	sanitized := sanitizeProxySensitiveTextForLog(trimmed, account, maxSanitizedProxyLogFieldLen)
	if sanitized == "" {
		return "-"
	}
	return sanitized
}

func sanitizeProxySensitiveTextForLog(raw string, account *service.Account, maxLen int) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ""
	}
	if account != nil && account.Proxy != nil {
		proxyURL := strings.TrimSpace(account.Proxy.URL())
		if rawName := strings.TrimSpace(account.Proxy.Name); rawName != "" && service.SanitizeProxyNameForLog(rawName) != rawName && rawName != proxyURL {
			cleaned = strings.ReplaceAll(cleaned, rawName, redactedProxyNameValue)
		}
		if proxyURL != "" {
			cleaned = strings.ReplaceAll(cleaned, proxyURL, "[REDACTED_URL]")
		}
		cleaned = proxyLogEmbeddedURLPattern.ReplaceAllString(cleaned, "[REDACTED_URL]")
		if pw := strings.TrimSpace(account.Proxy.Password); pw != "" {
			cleaned = strings.ReplaceAll(cleaned, pw, "[REDACTED]")
		}
		if user := strings.TrimSpace(account.Proxy.Username); user != "" && strings.Contains(cleaned, user+"@") {
			cleaned = strings.ReplaceAll(cleaned, user+"@", "[REDACTED]@")
		}
		if rawHost := strings.TrimSpace(account.Proxy.Host); rawHost != "" {
			if _, ok := sanitizeProxyHostForLog(rawHost); !ok {
				cleaned = strings.ReplaceAll(cleaned, rawHost, "[REDACTED]")
			}
		}
	}
	cleaned = service.SanitizeOpsErrorText(cleaned)
	cleaned = proxyLogEmbeddedURLPattern.ReplaceAllString(cleaned, "[REDACTED_URL]")
	cleaned = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, cleaned)
	cleaned = strings.TrimSpace(cleaned)
	if maxLen > 0 && len(cleaned) > maxLen {
		cleaned = cleaned[:maxLen]
	}
	return cleaned
}
