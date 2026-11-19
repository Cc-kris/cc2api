package service

// shouldPreserveOpenAIResponsesNoneReasoningEffort reports whether an explicit
// reasoning.effort=none is a real client choice rather than a catalog-only
// placeholder that compatibility normalization may remove.
func shouldPreserveOpenAIResponsesNoneReasoningEffort(account *Account) bool {
	if account == nil {
		return false
	}
	// Automatic passthrough forwards the request body by design. In particular,
	// none must not be deleted merely because the account is API-key based.
	if account.IsOpenAIPassthroughEnabled() {
		return true
	}
	return account.IsOpenAIOAuthLike()
}
