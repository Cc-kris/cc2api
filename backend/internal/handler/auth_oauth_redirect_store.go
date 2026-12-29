package handler

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/oauth"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

const (
	// oauthMaxRedirectLen bounds frontend redirect paths (including MCP OAuth query
	// parameters) to defend against DoS while accommodating long client_id/state/redirect_uri.
	oauthMaxRedirectLen = 8192

	// oauthRedirectCookieInlineMaxLen keeps inline base64url cookie values <= 2048 bytes,
	// comfortably below RFC 6265's 4096-byte per-cookie browser limit. Longer validated
	// redirect paths (1537..8192 bytes) are stored server-side bound to (provider, state).
	oauthRedirectCookieInlineMaxLen = 1536

	oauthRedirectRefPrefix          = "srv:"
	oauthRedirectStoreTTL           = 10 * time.Minute
	oauthRedirectRedisKeyPrefix     = "oauth:redirect:"
	oauthRedirectMemStoreMaxEntries = 4096
)

type oauthRedirectRecord struct {
	Provider   string `json:"provider"`
	StateHash  string `json:"state_hash"`
	RedirectTo string `json:"redirect_to"`
}

type oauthRedirectStore interface {
	Store(ctx context.Context, provider, state, redirectTo string, ttl time.Duration) (string, error)
	Consume(ctx context.Context, token, provider, state string) (string, bool, error)
}

func oauthRedirectHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func oauthRedirectLookupKey(provider, state, token string) string {
	return oauthRedirectHash(strings.ToLower(strings.TrimSpace(provider)) + "\x00" + state + "\x00" + token)
}

type redisOAuthRedirectStore struct {
	rdb *redis.Client
}

func newRedisOAuthRedirectStore(rdb *redis.Client) oauthRedirectStore {
	if rdb == nil {
		return nil
	}
	return &redisOAuthRedirectStore{rdb: rdb}
}

func (s *redisOAuthRedirectStore) Store(ctx context.Context, provider, state, redirectTo string, ttl time.Duration) (string, error) {
	if s == nil || s.rdb == nil {
		return "", errors.New("oauth redirect redis store is not configured")
	}
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" || state == "" || redirectTo == "" || ttl <= 0 {
		return "", errors.New("invalid oauth redirect store input")
	}
	token, err := oauth.GenerateState()
	if err != nil {
		return "", fmt.Errorf("generate oauth redirect token: %w", err)
	}
	payload, err := json.Marshal(oauthRedirectRecord{
		Provider:   provider,
		StateHash:  oauthRedirectHash(state),
		RedirectTo: redirectTo,
	})
	if err != nil {
		return "", fmt.Errorf("marshal oauth redirect record: %w", err)
	}
	key := oauthRedirectRedisKeyPrefix + oauthRedirectLookupKey(provider, state, token)
	if err := s.rdb.Set(ctx, key, payload, ttl).Err(); err != nil {
		return "", fmt.Errorf("store oauth redirect in redis: %w", err)
	}
	return token, nil
}

func (s *redisOAuthRedirectStore) Consume(ctx context.Context, token, provider, state string) (string, bool, error) {
	if s == nil || s.rdb == nil {
		return "", false, errors.New("oauth redirect redis store is not configured")
	}
	provider = strings.ToLower(strings.TrimSpace(provider))
	token = strings.TrimSpace(token)
	if provider == "" || state == "" || token == "" || len(token) > 128 {
		return "", false, nil
	}
	key := oauthRedirectRedisKeyPrefix + oauthRedirectLookupKey(provider, state, token)
	payload, err := s.rdb.GetDel(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("consume oauth redirect from redis: %w", err)
	}
	var rec oauthRedirectRecord
	if err := json.Unmarshal(payload, &rec); err != nil {
		return "", false, nil
	}
	expectedStateHash := oauthRedirectHash(state)
	if rec.Provider != provider || subtle.ConstantTimeCompare([]byte(rec.StateHash), []byte(expectedStateHash)) != 1 {
		return "", false, nil
	}
	return rec.RedirectTo, true, nil
}

type memoryOAuthRedirectEntry struct {
	record    oauthRedirectRecord
	expiresAt time.Time
}

type memoryOAuthRedirectStore struct {
	mu      sync.Mutex
	entries map[string]memoryOAuthRedirectEntry
}

func newMemoryOAuthRedirectStore() *memoryOAuthRedirectStore {
	return &memoryOAuthRedirectStore{
		entries: make(map[string]memoryOAuthRedirectEntry),
	}
}

func (s *memoryOAuthRedirectStore) Store(_ context.Context, provider, state, redirectTo string, ttl time.Duration) (string, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" || state == "" || redirectTo == "" || ttl <= 0 {
		return "", errors.New("invalid oauth redirect store input")
	}
	token, err := oauth.GenerateState()
	if err != nil {
		return "", fmt.Errorf("generate oauth redirect token: %w", err)
	}
	now := time.Now().UTC()
	key := oauthRedirectLookupKey(provider, state, token)

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) >= oauthRedirectMemStoreMaxEntries {
		for k, entry := range s.entries {
			if now.After(entry.expiresAt) {
				delete(s.entries, k)
			}
		}
	}
	if len(s.entries) >= oauthRedirectMemStoreMaxEntries {
		var oldestKey string
		var oldestExp time.Time
		for k, entry := range s.entries {
			if oldestKey == "" || entry.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = entry.expiresAt
			}
		}
		if oldestKey != "" {
			delete(s.entries, oldestKey)
		}
	}
	s.entries[key] = memoryOAuthRedirectEntry{
		record: oauthRedirectRecord{
			Provider:   provider,
			StateHash:  oauthRedirectHash(state),
			RedirectTo: redirectTo,
		},
		expiresAt: now.Add(ttl),
	}
	return token, nil
}

func (s *memoryOAuthRedirectStore) Consume(_ context.Context, token, provider, state string) (string, bool, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	token = strings.TrimSpace(token)
	if provider == "" || state == "" || token == "" || len(token) > 128 {
		return "", false, nil
	}
	key := oauthRedirectLookupKey(provider, state, token)
	now := time.Now().UTC()

	s.mu.Lock()
	entry, ok := s.entries[key]
	if ok {
		delete(s.entries, key)
	}
	s.mu.Unlock()

	if !ok || now.After(entry.expiresAt) {
		return "", false, nil
	}
	expectedStateHash := oauthRedirectHash(state)
	if entry.record.Provider != provider || subtle.ConstantTimeCompare([]byte(entry.record.StateHash), []byte(expectedStateHash)) != 1 {
		return "", false, nil
	}
	return entry.record.RedirectTo, true, nil
}

// SetOAuthRedirectRedisClient configures the Redis-backed store for long OAuth redirect targets.
func (h *AuthHandler) SetOAuthRedirectRedisClient(rdb *redis.Client) {
	if h == nil || rdb == nil {
		return
	}
	h.oauthRedirectStoreMu.Lock()
	defer h.oauthRedirectStoreMu.Unlock()
	h.oauthRedirectStore = newRedisOAuthRedirectStore(rdb)
}

func (h *AuthHandler) oauthRedirectStoreOrDefault() oauthRedirectStore {
	if h == nil {
		return newMemoryOAuthRedirectStore()
	}
	h.oauthRedirectStoreMu.Lock()
	defer h.oauthRedirectStoreMu.Unlock()
	if h.oauthRedirectStore == nil {
		h.oauthRedirectStore = newMemoryOAuthRedirectStore()
	}
	return h.oauthRedirectStore
}

func (h *AuthHandler) encodeOAuthRedirectCookieValue(ctx context.Context, provider, state, redirectTo string) (string, error) {
	sanitized := sanitizeFrontendRedirectPath(redirectTo)
	if sanitized == "" {
		return "", nil
	}
	if len(sanitized) <= oauthRedirectCookieInlineMaxLen {
		return encodeCookieValue(sanitized), nil
	}
	token, err := h.oauthRedirectStoreOrDefault().Store(ctx, provider, state, sanitized, oauthRedirectStoreTTL)
	if err != nil {
		return "", err
	}
	return encodeCookieValue(oauthRedirectRefPrefix + token), nil
}

func (h *AuthHandler) resolveOAuthRedirectFromCookie(c *gin.Context, cookieName, provider, state string) string {
	raw, err := readCookieDecoded(c, cookieName)
	if err != nil || raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, oauthRedirectRefPrefix) {
		token := strings.TrimPrefix(raw, oauthRedirectRefPrefix)
		stored, ok, consumeErr := h.oauthRedirectStoreOrDefault().Consume(c.Request.Context(), token, provider, state)
		if consumeErr != nil || !ok {
			return ""
		}
		return sanitizeFrontendRedirectPath(stored)
	}
	if len(raw) > oauthRedirectCookieInlineMaxLen {
		return ""
	}
	return sanitizeFrontendRedirectPath(raw)
}
