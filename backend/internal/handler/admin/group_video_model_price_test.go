package admin

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVideoModelPriceRequestJSON(t *testing.T) {
	for _, body := range []string{
		`{"video_model_prices":{"grok-imagine-video":{"720p":null}}}`,
		`{"video_model_prices":{"grok-imagine-video":null}}`,
		`{"video_model_prices":{"grok-imagine-video":{"720p":"0"}}}`,
	} {
		var req UpdateGroupRequest
		require.Error(t, json.Unmarshal([]byte(body), &req))
	}
	var req UpdateGroupRequest
	require.NoError(t, json.Unmarshal([]byte(`{}`), &req))
	require.Nil(t, req.VideoModelPrices)
	require.NoError(t, json.Unmarshal([]byte(`{"video_model_prices":{}}`), &req))
	require.NotNil(t, req.VideoModelPrices)
	require.Empty(t, req.VideoModelPrices)
	require.NoError(t, json.Unmarshal([]byte(`{"video_model_prices":{"grok-imagine-video":{"720p":0}}}`), &req))
	require.Equal(t, float64(0), req.VideoModelPrices["grok-imagine-video"]["720p"])
}
