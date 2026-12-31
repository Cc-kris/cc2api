package service

import (
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

const maxGeminiCredentialJSONDepth = 6

const (
	opsRedactedNonJSONPlaceholder  = "[REDACTED_NON_JSON_PAYLOAD]"
	opsRedactedMaxDepthPlaceholder = "[REDACTED_MAX_DEPTH]"
	maxSanitizedProxyNameLen       = 128
	redactedProxyNameValue         = "[REDACTED]"
)

var geminiCredentialPatterns = []*regexp.Regexp{
	regexp.MustCompile(`AQ\.Ab[0-9A-Za-z_-]{40,}`),
	regexp.MustCompile(`AIza[0-9A-Za-z_-]{35}`),
}

const (
	// Shared sensitive key alternations so query-parameter, quoted, and plain-text
	// key-value redaction stay aligned without drift.
	opsSecretPlainKeyNames      = `api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|session[_-]?token|client[_-]?secret|private[_-]?key|secret[_-]?key|token|secret|password|passwd|passphrase|cookie`
	opsSecretHeaderKeyNames     = `(?:proxy[_-]?)?authorization|x[_-]?api[_-]?key|x[_-]?goog[_-]?api[_-]?key|x[_-]?auth[_-]?token|set[_-]?cookie`
	opsSecretQueryExtraKeyNames = `key|auth|sig|signature|session(?:[_-]?id)?`
	opsSecretQuotedKeyNames     = opsSecretPlainKeyNames + `|` + opsSecretHeaderKeyNames
	opsSecretQueryKeyNames      = opsSecretQuotedKeyNames + `|` + opsSecretQueryExtraKeyNames
)

var (
	opsSecretGOCSPXPattern         = regexp.MustCompile(`GOCSPX-[0-9A-Za-z_-]{24,}`)
	opsSecretAuthHeaderPattern     = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_?&])((?:proxy[_-])?authorization\s*[:=]\s*)((?:(?:bearer|basic|token|digest|apikey)\s+)?[^\s,"';\r\n\}]+)`)
	opsSecretBearerPattern         = regexp.MustCompile(`(?i)\bbearer\s+[^\s,"';\r\n\}]+`)
	opsSecretCookieHeaderPattern   = regexp.MustCompile(`(?i)\b((?:set-)?cookie)\s*:\s*[^\r\n"]+`)
	opsSecretAPIKeyHeaderPattern   = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_?&])((?:x[_-]api[_-]key|x[_-]goog[_-]api[_-]key|api-key|x[_-]auth[_-]token)\s*[:=]\s*)([^\s,"';\r\n\}]+)`)
	opsSecretTokenPrefixPattern    = regexp.MustCompile(`(?i)\b(?:sk|ak|pk|rk|ya29|ghp|gho|ghu|ghs|github_pat|xox[baprs])[-_.A-Za-z0-9]{8,}\b`)
	opsSecretAWSKeyPattern         = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)
	opsSecretJWTPattern            = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}(?:\.[A-Za-z0-9_-]{5,})?\b`)
	opsSecretURLUserinfoPattern    = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^\s/@"'<>]+@)`)
	opsSecretQueryParamPattern     = regexp.MustCompile(`(?i)([?&](?:` + opsSecretQueryKeyNames + `)=)([^&#\s,"'<>]+)`)
	opsSecretKeyValueQuotedPattern = regexp.MustCompile(`(?i)("(?:` + opsSecretQuotedKeyNames + `)"\s*:\s*")([^"]*)(")`)
	opsSecretKeyValuePlainPattern  = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_?&])((?:` + opsSecretPlainKeyNames + `)\b\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,"';\r\n\}]+)`)
	proxyNameCredentialPattern     = regexp.MustCompile(`(?i)\b(?:user(?:name)?|pass(?:word|wd)?|pwd|auth|cred(?:ential)?|secret|token|api[_-]?key|cookie)\s*[:=]`)
)

// SanitizeProxyNameForLog preserves ordinary human-readable proxy labels while
// redacting names that embed URLs, userinfo, headers, tokens, or credentials.
// Returns "" for empty or whitespace-only inputs.
func SanitizeProxyNameForLog(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "://") ||
		strings.ContainsAny(trimmed, "@\r\n\x00") ||
		hasUnsafeControlBytes(trimmed) ||
		(strings.Contains(trimmed, "?") && strings.Contains(trimmed, "=")) ||
		proxyNameCredentialPattern.MatchString(trimmed) ||
		SanitizeOpsErrorText(trimmed) != trimmed {
		return redactedProxyNameValue
	}
	if len(trimmed) > maxSanitizedProxyNameLen {
		return truncateString(trimmed, maxSanitizedProxyNameLen)
	}
	return trimmed
}

// SanitizeOpsErrorText redacts credentials, Bearer tokens, API keys, auth/cookie
// headers, URL userinfo, and query secrets from Ops error messages and free text
// while preserving safe diagnostic structure (status codes, model names, request IDs).
func SanitizeOpsErrorText(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return raw
	}
	if value, ok := decodeGeminiCredentialJSON(trimmed); ok {
		redacted := redactOpsCredentialJSON(value, 0)
		if scalar, ok := redacted.(string); ok {
			return scalar
		}
		if encoded, err := json.Marshal(redacted); err == nil {
			return string(encoded)
		}
	}
	return redactOpsSecretStrings(raw)
}

// SanitizeOpsNonJSONPayload redacts non-JSON / free-text payloads before Ops
// enqueueing or storage, replacing unparseable JSON fragments or binary/control
// payloads with safe placeholders while bounding size.
func SanitizeOpsNonJSONPayload(raw string, maxBytes int) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	// Truncated or malformed JSON-looking fragments may cut through a secret field;
	// replace with a safe valid-JSON placeholder.
	if trimmed[0] == '{' || trimmed[0] == '[' {
		return `{"payload_truncated":true}`, true
	}
	if !utf8.ValidString(trimmed) || hasUnsafeControlBytes(trimmed) {
		return opsRedactedNonJSONPlaceholder, true
	}
	redacted := redactOpsSecretStrings(trimmed)
	if maxBytes > 0 && len(redacted) > maxBytes {
		return truncateString(redacted, maxBytes), true
	}
	return redacted, false
}

func hasUnsafeControlBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' {
			return true
		}
		if b == 0x7f {
			return true
		}
	}
	return false
}

// isInsideURLQueryParamKey reports whether keyStart falls within a URL query
// parameter name (e.g. "token" in "?access-token=..." or "secret" in
// "&custom-secret=...") by walking backwards over key characters [A-Za-z0-9_.-]
// and checking if the immediately preceding byte is '?' or '&'.
func isInsideURLQueryParamKey(s string, keyStart int) bool {
	if keyStart <= 0 || keyStart > len(s) {
		return false
	}
	i := keyStart
	for i > 0 {
		b := s[i-1]
		if (b >= 'a' && b <= 'z') ||
			(b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') ||
			b == '_' || b == '.' || b == '-' {
			i--
			continue
		}
		return b == '?' || b == '&'
	}
	return false
}

// replaceSecretWithQueryBoundary redacts matches of re where:
//   - group 1: leading boundary prefix
//   - group 2: key and separator (e.g. "password=" or "Authorization: ")
//   - group 3: matched credential value
//
// When the matched key sits inside a URL query parameter name, redaction stops
// at the first '&' or '#' (leaving empty values intact and resuming scanning at
// the delimiter so subsequent query secrets are also redacted). Outside URL
// query keys (CLI flags, HTTP headers, free text), the entire matched value is
// replaced with "[REDACTED]".
func replaceSecretWithQueryBoundary(s string, re *regexp.Regexp) string {
	loc := re.FindStringSubmatchIndex(s)
	if loc == nil {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	pos := 0
	for {
		matchEnd := pos + loc[1]
		keyStart := pos + loc[4]
		keySepEnd := pos + loc[5]
		valStart := pos + loc[6]
		valEnd := pos + loc[7]

		b.WriteString(s[pos:keySepEnd])

		val := s[valStart:valEnd]
		if isInsideURLQueryParamKey(s, keyStart) {
			if delim := strings.IndexAny(val, "&#"); delim >= 0 {
				if delim > 0 {
					b.WriteString("[REDACTED]")
				}
				pos = valStart + delim
			} else {
				b.WriteString("[REDACTED]")
				pos = matchEnd
			}
		} else {
			b.WriteString("[REDACTED]")
			pos = matchEnd
		}

		if pos >= len(s) {
			break
		}
		loc = re.FindStringSubmatchIndex(s[pos:])
		if loc == nil {
			b.WriteString(s[pos:])
			break
		}
	}
	return b.String()
}

func redactOpsSecretStrings(value string) string {
	if value == "" {
		return value
	}
	value = redactGeminiCredentialStrings(value)
	value = opsSecretGOCSPXPattern.ReplaceAllString(value, "GOCSPX-***")
	value = opsSecretURLUserinfoPattern.ReplaceAllString(value, `$1[REDACTED]@`)
	value = opsSecretQueryParamPattern.ReplaceAllString(value, `${1}[REDACTED]`)
	value = opsSecretCookieHeaderPattern.ReplaceAllString(value, `$1: [REDACTED]`)
	value = replaceSecretWithQueryBoundary(value, opsSecretAuthHeaderPattern)
	value = replaceSecretWithQueryBoundary(value, opsSecretAPIKeyHeaderPattern)
	value = opsSecretBearerPattern.ReplaceAllString(value, `Bearer [REDACTED]`)
	value = opsSecretKeyValueQuotedPattern.ReplaceAllString(value, `$1[REDACTED]$3`)
	value = replaceSecretWithQueryBoundary(value, opsSecretKeyValuePlainPattern)
	value = opsSecretJWTPattern.ReplaceAllString(value, `[REDACTED]`)
	value = opsSecretAWSKeyPattern.ReplaceAllString(value, `[REDACTED]`)
	value = opsSecretTokenPrefixPattern.ReplaceAllString(value, `[REDACTED]`)
	return value
}

func redactOpsCredentialJSON(value any, depth int) any {
	switch typed := value.(type) {
	case string:
		if nested, ok := decodeGeminiCredentialJSON(strings.TrimSpace(typed)); ok {
			switch nested.(type) {
			case map[string]any, []any:
				if depth >= maxGeminiCredentialJSONDepth {
					return opsRedactedMaxDepthPlaceholder
				}
				if encoded, err := json.Marshal(redactOpsCredentialJSON(nested, depth+1)); err == nil {
					typed = string(encoded)
				}
			}
		}
		return redactOpsSecretStrings(typed)
	case []any:
		if depth >= maxGeminiCredentialJSONDepth {
			return opsRedactedMaxDepthPlaceholder
		}
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = redactOpsCredentialJSON(item, depth+1)
		}
		return out
	case map[string]any:
		if depth >= maxGeminiCredentialJSONDepth {
			return opsRedactedMaxDepthPlaceholder
		}
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			if isSensitiveKey(key) {
				out[key] = "[REDACTED]"
				continue
			}
			out[key] = redactOpsCredentialJSON(item, depth+1)
		}
		return out
	default:
		return value
	}
}

// redactGeminiCredentialText redacts only Gemini credential-shaped strings while
// preserving surrounding provider diagnostics. The shared logredact text pass is
// broader (emails, generic tokens) and would alter unrelated upstream messages,
// so it is intentionally not applied to structured Ops/Gemini data here.
func redactGeminiCredentialText(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return raw
	}
	value, ok := decodeGeminiCredentialJSON(trimmed)
	if !ok {
		return redactGeminiCredentialStrings(raw)
	}
	redacted := redactGeminiCredentialJSON(value, 0)
	if scalar, ok := redacted.(string); ok {
		return scalar
	}
	encoded, err := json.Marshal(redacted)
	if err != nil {
		return redactGeminiCredentialStrings(raw)
	}
	return string(encoded)
}

// Legacy upstream_errors stores detail as a JSON string nested inside another
// JSON array. Recurse into object/array JSON strings so those old records are
// also safe to read, without changing their representation or numeric codes.
func redactGeminiCredentialJSON(value any, depth int) any {
	switch typed := value.(type) {
	case string:
		if nested, ok := decodeGeminiCredentialJSON(strings.TrimSpace(typed)); ok {
			switch nested.(type) {
			case map[string]any, []any:
				if depth >= maxGeminiCredentialJSONDepth {
					return opsRedactedMaxDepthPlaceholder
				}
				if encoded, err := json.Marshal(redactGeminiCredentialJSON(nested, depth+1)); err == nil {
					typed = string(encoded)
				}
			}
		}
		return redactGeminiCredentialStrings(typed)
	case []any:
		if depth >= maxGeminiCredentialJSONDepth {
			return opsRedactedMaxDepthPlaceholder
		}
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = redactGeminiCredentialJSON(item, depth+1)
		}
		return out
	case map[string]any:
		if depth >= maxGeminiCredentialJSONDepth {
			return opsRedactedMaxDepthPlaceholder
		}
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			if isSensitiveKey(key) {
				out[key] = "[REDACTED]"
				continue
			}
			out[key] = redactGeminiCredentialJSON(item, depth+1)
		}
		return out
	default:
		return value
	}
}

func redactGeminiCredentialStrings(value string) string {
	value = geminiCredentialPatterns[0].ReplaceAllString(value, "AQ.***")
	return geminiCredentialPatterns[1].ReplaceAllString(value, "AIza***")
}

func decodeGeminiCredentialJSON(raw string) (any, bool) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, false
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return value, true
}
