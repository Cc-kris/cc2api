package apicompat

import (
	"encoding/json"
	"testing"
)

func TestResponsesToAnthropicRequestHaiku55Sampling(t *testing.T) {
	defaultTopP := 0.99
	nonDefaultTopP := 0.9
	defaultTemperature := 1.0
	nonDefaultTemperature := 0.7
	cases := []struct {
		name        string
		temperature *float64
		topP        *float64
		wantErr     bool
	}{
		{name: "top_p default accepted", topP: &defaultTopP},
		{name: "temperature default accepted", temperature: &defaultTemperature},
		{name: "top_p nondefault rejected", topP: &nonDefaultTopP, wantErr: true},
		{name: "temperature nondefault rejected", temperature: &nonDefaultTemperature, wantErr: true},
		{name: "both rejected", temperature: &defaultTemperature, topP: &defaultTopP, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := &ResponsesRequest{
				Model:       "claude-haiku-5-5",
				Input:       json.RawMessage(`"hello"`),
				Temperature: tc.temperature,
				TopP:        tc.topP,
			}
			got, err := ResponsesToAnthropicRequest(req)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected sampling validation error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.topP != nil && (got.TopP == nil || *got.TopP != 0.99 || got.Temperature != nil) {
				t.Fatalf("top_p-only input changed unexpectedly: %#v", got)
			}
		})
	}
}
