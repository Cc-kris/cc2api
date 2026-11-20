package handler

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type ac135OwnerUpstream struct {
	service.HTTPUpstream
	bodies [][]byte
}

func (u *ac135OwnerUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.bodies = append(u.bodies, body)
	id := "resp_ac135_continued"
	if len(u.bodies) == 1 {
		id = "resp_ac135_original"
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"` + id + `","object":"response","status":"completed","model":"gpt-5.4","output":[],"usage":{"input_tokens":4,"output_tokens":1}}`)),
	}, nil
}

type ac135OwnerCacheKey struct {
	groupID int64
	hash    string
}

// Shared by separate gateway services so reads exercise the production
// state store's backing-cache path, not the writer's process-local map.
type ac135OwnerBackingCache struct {
	service.GatewayCache
	entries    map[ac135OwnerCacheKey]int64
	ownerReads []ac135OwnerCacheKey
	failKey    ac135OwnerCacheKey
	faults     int
}

func (c *ac135OwnerBackingCache) SetSessionAccountID(_ context.Context, groupID int64, hash string, id int64, _ time.Duration) error {
	c.entries[ac135OwnerCacheKey{groupID, hash}] = id
	return nil
}

func (c *ac135OwnerBackingCache) GetSessionAccountID(_ context.Context, groupID int64, hash string) (int64, error) {
	key := ac135OwnerCacheKey{groupID, hash}
	if strings.HasPrefix(hash, "openai:http-response-owner:") {
		c.ownerReads = append(c.ownerReads, key)
	}
	if c.failKey.hash != "" && key == c.failKey {
		c.faults++
		return 0, errors.New("synthetic owner cache read failure")
	}
	return c.entries[key], nil
}

func (c *ac135OwnerBackingCache) RefreshSessionTTL(context.Context, int64, string, time.Duration) error {
	return nil
}

func (c *ac135OwnerBackingCache) DeleteSessionAccountID(_ context.Context, groupID int64, hash string) error {
	delete(c.entries, ac135OwnerCacheKey{groupID, hash})
	return nil
}

func TestV06AC135ResponsesContinuationChecksAuthenticatedOwner(t *testing.T) {
	account := restrictedOpenAIAccount(9913)
	account.Extra = map[string]any{"openai_passthrough": true}
	upstream := &ac135OwnerUpstream{}
	h := newOpenAINoAccountTestHandler(t, []service.Account{account}, upstream)

	// Let the successful Responses handler bind the owner in its production
	// in-memory store rather than seeding the binding directly in the test.
	c, rec := newOpenAINoAccountTestContext("/v1/responses", `{"model":"gpt-5.4","input":"first turn","stream":false}`)
	h.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	const previousResponseID = "resp_ac135_original"
	require.Equal(t, previousResponseID, gjson.GetBytes(rec.Body.Bytes(), "id").String())
	require.Len(t, upstream.bodies, 1)

	const continuation = `{"model":"gpt-5.4","input":"next turn","stream":false,"previous_response_id":"` + previousResponseID + `"}`
	t.Run("same_user_different_key", func(t *testing.T) {
		c, rec := newOpenAINoAccountTestContext("/v1/responses", continuation)
		key, ok := middleware.GetAPIKeyFromContext(c)
		require.True(t, ok)
		key.ID = 1903 // second key held by the original fixture user
		h.Responses(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "resp_ac135_continued", gjson.GetBytes(rec.Body.Bytes(), "id").String())
		require.Len(t, upstream.bodies, 2)
		require.Equal(t, previousResponseID, gjson.GetBytes(upstream.bodies[1], "previous_response_id").String())
	})
	t.Run("different_user_denied_before_dispatch", func(t *testing.T) {
		c, rec := newOpenAINoAccountTestContext("/v1/responses", continuation)
		key, ok := middleware.GetAPIKeyFromContext(c)
		require.True(t, ok)
		key.ID = 1904
		key.User = &service.User{ID: 1905, Status: service.StatusActive}
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID})
		before := len(upstream.bodies)
		h.Responses(c)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.JSONEq(t, `{"error":{"type":"invalid_request_error","message":"previous_response_id is not available for this user"}}`, rec.Body.String())
		require.Len(t, upstream.bodies, before)
	})
}

func TestV06AC135ResponsesContinuationFailsClosedOnBackingOwnerReadError(t *testing.T) {
	account := restrictedOpenAIAccount(9913)
	account.Extra = map[string]any{"openai_passthrough": true}
	upstream := &ac135OwnerUpstream{}
	cache := &ac135OwnerBackingCache{entries: make(map[ac135OwnerCacheKey]int64)}
	writer := newOpenAINoAccountTestHandlerWithCache(t, []service.Account{account}, upstream, cache)

	// Bind through a successful response. No owner records are preseeded.
	c, rec := newOpenAINoAccountTestContext("/v1/responses", `{"model":"gpt-5.4","input":"first turn","stream":false}`)
	writer.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	const previousResponseID = "resp_ac135_original"
	require.Equal(t, previousResponseID, gjson.GetBytes(rec.Body.Bytes(), "id").String())
	require.Len(t, upstream.bodies, 1)
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(previousResponseID)))
	userBinding := ac135OwnerCacheKey{4301, "openai:http-response-owner:user:" + hash}
	keyBinding := ac135OwnerCacheKey{4301, "openai:http-response-owner:key:" + hash}
	require.EqualValues(t, 1902, cache.entries[userBinding])
	require.EqualValues(t, 1901, cache.entries[keyBinding])

	// A fresh service lacks the writer's local binding. The backing cache still
	// contains the matching user and key, but fails on the second lookup.
	reader := newOpenAINoAccountTestHandlerWithCache(t, []service.Account{account}, upstream, cache)
	continueAsSameUserWithNewKey := func() *httptest.ResponseRecorder {
		t.Helper()
		c, rec := newOpenAINoAccountTestContext("/v1/responses", `{"model":"gpt-5.4","input":"next turn","stream":false,"previous_response_id":"`+previousResponseID+`"}`)
		key, ok := middleware.GetAPIKeyFromContext(c)
		require.True(t, ok)
		key.ID = 1903
		reader.Responses(c)
		return rec
	}
	cache.ownerReads = nil
	cache.failKey = keyBinding
	rejected := continueAsSameUserWithNewKey()
	require.Equal(t, http.StatusBadRequest, rejected.Code, rejected.Body.String())
	require.JSONEq(t, `{"error":{"type":"invalid_request_error","message":"previous_response_id is not available for this user"}}`, rejected.Body.String())
	require.Equal(t, []ac135OwnerCacheKey{userBinding, keyBinding}, cache.ownerReads)
	require.Equal(t, 1, cache.faults)
	require.Len(t, upstream.bodies, 1, "owner lookup error must not dispatch")

	// Removing only the fault permits the same request through the same reader.
	// This also proves the error did not populate its local owner map.
	cache.ownerReads = nil
	cache.failKey = ac135OwnerCacheKey{}
	accepted := continueAsSameUserWithNewKey()
	require.Equal(t, http.StatusOK, accepted.Code, accepted.Body.String())
	require.Equal(t, "resp_ac135_continued", gjson.GetBytes(accepted.Body.Bytes(), "id").String())
	require.Equal(t, []ac135OwnerCacheKey{userBinding, keyBinding}, cache.ownerReads)
	require.Len(t, upstream.bodies, 2)
	require.Equal(t, previousResponseID, gjson.GetBytes(upstream.bodies[1], "previous_response_id").String())
}
