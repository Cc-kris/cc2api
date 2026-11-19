package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResponsesToAnthropicRequestHaiku55Sampling(t *testing.T) {
	defaultTopP := 0.99
	nonDefaultTopP := 0.9
	interiorTopP := 0.995
	upperTopP := 1.0
	defaultTemperature := 1.0
	nonDefaultTemperature := 0.7
	cases := []struct {
		name        string
		model       string
		temperature *float64
		topP        *float64
		wantErr     string
	}{
		{name: "top_p default accepted", topP: &defaultTopP},
		{name: "temperature default accepted", temperature: &defaultTemperature},
		{name: "top_p nondefault rejected", topP: &nonDefaultTopP, wantErr: "top_p"},
		{name: "top_p 0.995 rejected", topP: &interiorTopP, wantErr: "top_p"},
		{name: "top_p 1 rejected", topP: &upperTopP, wantErr: "top_p"},
		{name: "temperature nondefault rejected", temperature: &nonDefaultTemperature, wantErr: "temperature"},
		{name: "both rejected", temperature: &defaultTemperature, topP: &defaultTopP, wantErr: "together"},
		{name: "Sonnet 5.5 top_p 0.995 unchanged", model: "claude-sonnet-5-5", topP: &interiorTopP},
		{name: "Sonnet 5.5 top_p 1 unchanged", model: "claude-sonnet-5-5", topP: &upperTopP},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model := tc.model
			if model == "" {
				model = "claude-haiku-5-5"
			}
			req := &ResponsesRequest{
				Model: model,
				Input: json.RawMessage(`"hello"`),
			}
			// Keep expected values independent of the converter's input pointers.
			if tc.temperature != nil {
				temperature := *tc.temperature
				req.Temperature = &temperature
			}
			if tc.topP != nil {
				topP := *tc.topP
				req.TopP = &topP
			}
			got, err := ResponsesToAnthropicRequest(req)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.topP, got.TopP)
			require.Equal(t, tc.temperature, got.Temperature)
		})
	}

	t.Run("string top_p rejected at decode", func(t *testing.T) {
		var req ResponsesRequest
		var typeErr *json.UnmarshalTypeError
		err := json.Unmarshal([]byte(`{"model":"claude-haiku-5-5","input":"hello","top_p":"0.99"}`), &req)
		require.ErrorAs(t, err, &typeErr)
		require.Equal(t, "top_p", typeErr.Field)
	})
}
