package repository

// groupModelAllowlistForStore keeps groups.model_allowlist NOT NULL: nil is stored as {}.
func groupModelAllowlistForStore(in map[string][]string) map[string][]string {
	if in == nil {
		return map[string][]string{}
	}
	return in
}
