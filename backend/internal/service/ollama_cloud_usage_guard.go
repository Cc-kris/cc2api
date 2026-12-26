package service

import "regexp"

// ollamaCloudSessionSecretPattern matches cookie, session, token, and
// authorization values in text, so error messages from a probe can be logged
// without leaking a browser session or a key. A bare "session" or
// "session_token" value is masked. "session_id" is not matched: the id is a
// correlation key and stays readable in audit and log lines (AC215).
var ollamaCloudSessionSecretPattern = regexp.MustCompile(`(?i)((?:set-)?cookie|session(?:[_-]?(?:token|cookie))?|authorization|bearer|api[_-]?key)(\s*[:=]\s*|\s+)(?:bearer\s+)?[^\s;,"']+`)

// redactOllamaCloudSession masks cookie, session, token, and key values in text.
// The label stays so the message is still readable.
func redactOllamaCloudSession(text string) string {
	return ollamaCloudSessionSecretPattern.ReplaceAllString(text, "${1}${2}[REDACTED]")
}

// cloneOllamaCloudAccount copies the credentials, proxy and cooldown state
// used by the fetch and the guarded write.
func cloneOllamaCloudAccount(account *Account) *Account {
	if account == nil {
		return nil
	}
	probeAccount := &Account{
		ID:               account.ID,
		Platform:         account.Platform,
		Type:             account.Type,
		Credentials:      cloneOllamaCloudCredentials(account.Credentials),
		Concurrency:      account.Concurrency,
		ProxyID:          cloneInt64Pointer(account.ProxyID),
		RateLimitedAt:    cloneTimePtr(account.RateLimitedAt),
		RateLimitResetAt: cloneTimePtr(account.RateLimitResetAt),
	}
	if account.Proxy != nil {
		proxy := *account.Proxy
		probeAccount.Proxy = &proxy
	}
	return probeAccount
}

func cloneOllamaCloudCredentials(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = cloneOllamaCloudValue(value)
	}
	return out
}

func cloneOllamaCloudValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneOllamaCloudCredentials(typed)
	case []any:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = cloneOllamaCloudValue(typed[i])
		}
		return out
	default:
		return value
	}
}
