package config

import (
	"math"
	"testing"
)

func TestValidateOpenAIWSSchedulerScoreWeightsUpstreamCost(t *testing.T) {
	cases := []struct {
		name    string
		w       GatewayOpenAIWSSchedulerScoreWeights
		wantErr bool
	}{
		{
			name:    "default upstream_cost 0 keeps base weights valid",
			w:       GatewayOpenAIWSSchedulerScoreWeights{Priority: 1, Load: 1, Queue: 0.7, ErrorRate: 0.8, TTFT: 0.5, UpstreamCost: 0},
			wantErr: false,
		},
		{
			name:    "positive upstream_cost is valid",
			w:       GatewayOpenAIWSSchedulerScoreWeights{Priority: 1, UpstreamCost: 0.25},
			wantErr: false,
		},
		{
			name:    "upstream_cost as the only positive weight is rejected",
			w:       GatewayOpenAIWSSchedulerScoreWeights{UpstreamCost: 0.1},
			wantErr: true,
		},
		{
			name:    "negative upstream_cost is rejected",
			w:       GatewayOpenAIWSSchedulerScoreWeights{Priority: 1, UpstreamCost: -0.1},
			wantErr: true,
		},
		{
			name:    "NaN upstream_cost is rejected",
			w:       GatewayOpenAIWSSchedulerScoreWeights{Priority: 1, UpstreamCost: math.NaN()},
			wantErr: true,
		},
		{
			name:    "+Inf upstream_cost is rejected",
			w:       GatewayOpenAIWSSchedulerScoreWeights{Priority: 1, UpstreamCost: math.Inf(1)},
			wantErr: true,
		},
		{
			name:    "all zero weights including upstream_cost are rejected",
			w:       GatewayOpenAIWSSchedulerScoreWeights{},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		err := validateOpenAIWSSchedulerScoreWeights(tc.w)
		if (err != nil) != tc.wantErr {
			t.Fatalf("%s: err=%v, wantErr=%v", tc.name, err, tc.wantErr)
		}
	}
}
