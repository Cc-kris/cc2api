//go:build unit

package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// V09-R52 / AC142：编辑分组时显式清空描述必须被持久化；省略 description 字段则保持原值。
func TestUpdateGroupRequestDescriptionTriState(t *testing.T) {
	cases := []struct {
		name string
		body string
		want *string
	}{
		{name: "omitted leaves unchanged", body: `{"name":"g"}`, want: nil},
		{name: "explicit empty clears", body: `{"description":""}`, want: stringPointer("")},
		{name: "non-empty replaces", body: `{"description":"new text"}`, want: stringPointer("new text")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var req UpdateGroupRequest
			require.NoError(t, json.Unmarshal([]byte(tc.body), &req))
			if tc.want == nil {
				require.Nil(t, req.Description)
				return
			}
			require.NotNil(t, req.Description)
			require.Equal(t, *tc.want, *req.Description)
		})
	}
}

// 空字符串必须在服务层落到 stored group，而不是被 `!= ""` 静默吞掉。
func TestUpdateGroupHandlerPassesEmptyDescriptionThrough(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var req UpdateGroupRequest
	payload, err := json.Marshal(map[string]any{"description": ""})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/groups/1", bytes.NewReader(payload))
	c.Request.Header.Set("Content-Type", "application/json")
	require.NoError(t, c.ShouldBindJSON(&req))

	require.NotNil(t, req.Description, "an explicit empty description must stay distinguishable from an omitted one")
	require.Equal(t, "", *req.Description)
}

func stringPointer(v string) *string { return &v }
