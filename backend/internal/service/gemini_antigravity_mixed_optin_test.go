//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGeminiMessagesCompatService_AntigravityGeminiModelIDsMixedOptIn(t *testing.T) {
	ctx := context.Background()
	repo := &mockAccountRepoForGemini{accounts: []Account{
		{ID: 1, Platform: PlatformAntigravity, Status: StatusActive, Schedulable: true, Extra: map[string]any{"mixed_scheduling": true}, Credentials: map[string]any{"model_mapping": map[string]any{"gemini-3.8-flash": "gemini-3.8-flash", "claude-x": "claude-x"}}},
		{ID: 2, Platform: PlatformAntigravity, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": map[string]any{"gemini-opted-out": "gemini-opted-out"}}},
	}}
	svc := &GeminiMessagesCompatService{accountRepo: repo}

	// Antigravity accounts with any model_mapping also receive built-in
	// passthrough defaults, so assert membership rather than the full list.
	optIn, err := svc.AntigravityGeminiModelIDs(ctx, nil, true)
	require.NoError(t, err)
	require.Contains(t, optIn, "gemini-3.8-flash")
	require.NotContains(t, optIn, "gemini-opted-out")
	require.NotContains(t, optIn, "claude-x")

	all, err := svc.AntigravityGeminiModelIDs(ctx, nil, false)
	require.NoError(t, err)
	require.Contains(t, all, "gemini-3.8-flash")
	require.Contains(t, all, "gemini-opted-out")
	require.NotContains(t, all, "claude-x")
}
