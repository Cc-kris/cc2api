package service

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAliasOpenAIOAuthReservedToolNamesIsAtomic(t *testing.T) {
	body := map[string]any{"tools": []any{
		map[string]any{"type": "function", "name": "python"},
		map[string]any{"type": "function", "name": "python__sub2api"},
	}}
	_, changed, err := aliasOpenAIOAuthReservedToolNames(body)
	require.Error(t, err)
	require.False(t, changed)
	require.Equal(t, "python", body["tools"].([]any)[0].(map[string]any)["name"])
}

func TestAliasOpenAIOAuthReservedToolNamesRestoresResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	body, reverse, changed, err := aliasOpenAIOAuthReservedToolNamesBody([]byte(`{"tools":[{"type":"function","name":"python"}]}`))
	require.NoError(t, err)
	require.True(t, changed)
	setCodexToolNameReverse(ctx, reverse)
	require.Contains(t, string(body), "python__sub2api")
	restored := restoreCodexToolNamesFromContext(ctx, []byte(`{"type":"response.completed","output":[{"type":"function_call","name":"python__sub2api"}]}`))
	require.Contains(t, string(restored), `"name":"python"`)
}
