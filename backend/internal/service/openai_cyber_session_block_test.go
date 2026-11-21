package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type cyberSessionOverflowStore struct {
	active  bool
	scopes  []string
	lookups [][]string
}

func (*cyberSessionOverflowStore) SetCyberSessionBlocked(context.Context, string, []string, time.Duration) error {
	panic("unexpected fixture write")
}

func (s *cyberSessionOverflowStore) IsCyberSessionScopeActive(_ context.Context, scope string) (bool, error) {
	s.scopes = append(s.scopes, scope)
	return s.active, nil
}

func (s *cyberSessionOverflowStore) FindCyberSessionBlocked(_ context.Context, keys []string) (string, error) {
	s.lookups = append(s.lookups, keys)
	return "", nil
}

func TestOpenAICyberSessionOverflowRequiresActiveScope(t *testing.T) {
	messages := make([]map[string]string, 257)
	for i := range messages {
		messages[i] = map[string]string{"role": "user", "content": fmt.Sprintf("fixture turn %d", i)}
	}
	for _, tc := range []struct {
		name                  string
		active                bool
		prefixes, wantLookups int
		want                  string
	}{
		{"active_at_limit", true, 256, 1, ""},
		{"active_overflow", true, 257, 0, cyberSessionTranscriptLookupOverflowBlockKey},
		{"inactive_overflow", false, 257, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{"messages": messages[:tc.prefixes]})
			require.NoError(t, err)
			store := &cyberSessionOverflowStore{active: tc.active}
			const id, ip, ua = int64(41), "192.0.2.9", "fixture-browser"
			got := findCyberSessionBlockedForRequest(context.Background(), store, id, nil, body, ip, ua)
			require.Equal(t, tc.want, got)
			require.Equal(t, []string{CyberSessionScopeKey(id, ip, ua)}, store.scopes)
			require.Len(t, store.lookups, tc.wantLookups)
			if tc.wantLookups != 0 {
				require.Len(t, store.lookups[0], 256)
			}
		})
	}
}
