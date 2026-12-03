package service

import (
	"net/http"
)

// OpenAIAgentIdentityCompat is an account-scoped identity projection shared by
// HTTP, WebSocket and compact/probe request builders.
//
// Headers and Metadata contain only non-authentication identity values.  They
// never contain access/refresh/id tokens, API keys, or generated identifiers.
// Callers receive fresh maps from the resolver and may safely modify them.
type OpenAIAgentIdentityCompat struct {
	Headers  http.Header
	Metadata map[string]any
}

// OpenAIAgentIdentity is a concise alias for the compatibility projection.
type OpenAIAgentIdentity = OpenAIAgentIdentityCompat

// ResolveOpenAIAgentIdentityCompat returns the account-owned Codex identity
// fields for all outbound transports. With fingerprint convergence now handling
// device/session identifiers, this only manages non-fingerprint identity state.
func ResolveOpenAIAgentIdentityCompat(account *Account) OpenAIAgentIdentityCompat {
	identity := OpenAIAgentIdentityCompat{
		Headers:  make(http.Header),
		Metadata: make(map[string]any),
	}
	if account == nil {
		return identity
	}
	return identity
}

// ResolveOpenAIAgentIdentity is the short public resolver used by request
// builders that do not need the compatibility suffix in the function name.
func ResolveOpenAIAgentIdentity(account *Account) OpenAIAgentIdentityCompat {
	return ResolveOpenAIAgentIdentityCompat(account)
}

// resolveOpenAIAgentIdentity is kept package-local for HTTP/WS/probe helpers
// and makes the policy easy to consume without exposing mutable account data.
func resolveOpenAIAgentIdentity(account *Account) OpenAIAgentIdentityCompat {
	return ResolveOpenAIAgentIdentityCompat(account)
}

// ResolveOpenAIAgentIdentityHeaders returns a fresh request-header map.
func ResolveOpenAIAgentIdentityHeaders(account *Account) http.Header {
	return ResolveOpenAIAgentIdentityCompat(account).Headers
}

// ResolveOpenAIAgentIdentityMetadata returns a fresh client_metadata map.
func ResolveOpenAIAgentIdentityMetadata(account *Account) map[string]any {
	return ResolveOpenAIAgentIdentityCompat(account).Metadata
}

// ApplyTo merges this projection into an outbound request and client_metadata
// map.  Only policy-owned keys are written; unrelated caller metadata remains
// untouched.  Nil destinations are accepted as a no-op for that destination.
func (identity OpenAIAgentIdentityCompat) ApplyTo(headers http.Header, metadata map[string]any) {
	if headers != nil {
		for key, values := range identity.Headers {
			if len(values) == 0 {
				continue
			}
			headers.Set(key, values[0])
		}
	}
	if metadata != nil {
		for key, value := range identity.Metadata {
			metadata[key] = value
		}
	}
}

