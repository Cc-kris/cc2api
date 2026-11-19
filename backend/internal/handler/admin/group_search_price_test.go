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

type groupSearchPriceAdminStub struct {
	service.AdminService
	updated *service.UpdateGroupInput
}

func (s *groupSearchPriceAdminStub) UpdateGroup(_ context.Context, id int64, input *service.UpdateGroupInput) (*service.Group, error) {
	s.updated = input
	return &service.Group{ID: id, SearchPricePer1K: input.SearchPricePer1K}, nil
}

func TestAdminGroupSearchPricePatch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &groupSearchPriceAdminStub{}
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
	for _, tc := range []struct {
		input    string
		provided bool
		price    string
	}{
		{`{}`, false, ""}, {`{"search_price_per_1k":null}`, true, ""},
		{`{"search_price_per_1k":0}`, true, "0"}, {`{"search_price_per_1k":"12.34567891"}`, true, "12.34567891"},
	} {
		res := call(http.MethodPut, "/groups/1", tc.input)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		require.Equal(t, tc.provided, stub.updated.SearchPriceProvided)
		if tc.price == "" {
			require.Nil(t, stub.updated.SearchPricePer1K)
		} else {
			require.Equal(t, tc.price, stub.updated.SearchPricePer1K.String())
			require.Contains(t, res.Body.String(), `"search_price_per_1k":"`+tc.price+`"`)
		}
	}
	stub.updated = nil
	require.Equal(t, http.StatusBadRequest, call(http.MethodPut, "/groups/1", `{"search_price_per_1k":-1}`).Code)
	require.Nil(t, stub.updated)
	require.Equal(t, http.StatusBadRequest, call(http.MethodPost, "/groups", `{"name":"grok","search_price_per_1k":-1}`).Code)
}
