package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"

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
