package service

import "context"

type accountCredentialsUpdater interface {
	UpdateCredentials(ctx context.Context, id int64, credentials map[string]any) error
}

func persistAccountCredentials(ctx context.Context, repo AccountRepository, account *Account, credentials map[string]any) error {
	if repo == nil || account == nil {
		return nil
	}

	// Spark 影子不持有凭据：调度时透明解析到母账号 token，任何写入都会让身份漂移。
	if account.IsShadow() {
		return nil
	}

	account.Credentials = cloneCredentials(credentials)
	if updater, ok := any(repo).(accountCredentialsUpdater); ok {
		return updater.UpdateCredentials(ctx, account.ID, account.Credentials)
	}
	return repo.Update(ctx, account)
}

func cloneCredentials(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	cloned, ok := deepCloneCredentialValue(in).(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return cloned
}

func cloneCredentialMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	return cloneCredentials(in)
}

// deepCloneCredentialValue copies nested maps and slices so later writes to a
// clone never alias the stored credential tree.
func deepCloneCredentialValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = deepCloneCredentialValue(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = deepCloneCredentialValue(val)
		}
		return out
	default:
		return v
	}
}
