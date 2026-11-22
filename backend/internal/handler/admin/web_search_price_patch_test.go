package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type webSearchPriceAdminStub struct {
	service.AdminService
	updated *service.UpdateGroupInput
}

func (s *webSearchPriceAdminStub) UpdateGroup(_ context.Context, id int64, input *service.UpdateGroupInput) (*service.Group, error) {
	s.updated = input
	return &service.Group{ID: id, WebSearchPricePerCall: input.WebSearchPricePerCall}, nil
}

func TestAdminGroupWebSearchPricePerCallPatchCandidate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &webSearchPriceAdminStub{}
	h := NewGroupHandler(stub, nil, nil)
	r := gin.New()
	r.PUT("/groups/:id", h.Update)
	r.POST("/groups", h.Create)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		return res
	}

	// omitted: not provided, so the stored value must be left alone.
	stub.updated = nil
	res := call(http.MethodPut, "/groups/1", `{}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.False(t, stub.updated.WebSearchPriceProvided)
	require.Nil(t, stub.updated.WebSearchPricePerCall)

	// explicit null: provided, and clears the value back to the default.
	stub.updated = nil
	res = call(http.MethodPut, "/groups/1", `{"web_search_price_per_call":null}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.True(t, stub.updated.WebSearchPriceProvided)
	require.Nil(t, stub.updated.WebSearchPricePerCall)

	// explicit zero: provided, value zero (free), not nil.
	stub.updated = nil
	res = call(http.MethodPut, "/groups/1", `{"web_search_price_per_call":0}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.True(t, stub.updated.WebSearchPriceProvided)
	require.NotNil(t, stub.updated.WebSearchPricePerCall)
	require.True(t, stub.updated.WebSearchPricePerCall.IsZero())
	require.Contains(t, res.Body.String(), `"web_search_price_per_call":"0"`)

	// quoted decimal and bare decimal both parse.
	for _, body := range []string{`{"web_search_price_per_call":"0.01"}`, `{"web_search_price_per_call":0.01}`} {
		stub.updated = nil
		res = call(http.MethodPut, "/groups/1", body)
		require.Equal(t, http.StatusOK, res.Code, body)
		require.Equal(t, "0.01", stub.updated.WebSearchPricePerCall.String(), body)
	}

	// invalid values: 400 and the admin service is never reached.
	for _, body := range []string{
		`{"web_search_price_per_call":"abc"}`,
		`{"web_search_price_per_call":true}`,
		`{"web_search_price_per_call":-1}`,
		`{"web_search_price_per_call":"0.000000001"}`,
		`{"web_search_price_per_call":"1e12"}`,
	} {
		stub.updated = nil
		require.Equal(t, http.StatusBadRequest, call(http.MethodPut, "/groups/1", body).Code, body)
		require.Nil(t, stub.updated, body)
	}

	// create path rejects a negative value as well.
	require.Equal(t, http.StatusBadRequest, call(http.MethodPost, "/groups", `{"name":"ws","web_search_price_per_call":-1}`).Code)
}
