package service

import (
	"io"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
)

func TestGrokSSEPrefiltersRespectConfiguredEventLimits(t *testing.T) {
	filters := []struct {
		name string
		wrap func(io.ReadCloser, *config.Config) io.ReadCloser
	}{
		{"billing_ping", func(source io.ReadCloser, cfg *config.Config) io.ReadCloser {
			return newGrokResponsesBillingPingFilterBody(source, &Account{Platform: PlatformGrok}, cfg.Gateway.MaxLineSize, cfg)
		}},
		{"client_tools", func(source io.ReadCloser, cfg *config.Config) io.ReadCloser {
			return newGrokResponsesClientToolStreamBody(source, apicompat.ResponsesClientToolMapping{}, cfg.Gateway.MaxLineSize, cfg)
		}},
	}
	for _, filter := range filters {
		t.Run(filter.name, func(t *testing.T) {
			for _, tc := range []struct {
				name    string
				gateway config.GatewayConfig
				wire    string
				limited bool
			}{
				{
					name:    "byte_limit",
					gateway: config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxBytes: 64},
					wire:    strings.Repeat(": "+strings.Repeat("x", 30)+"\n", 3) + "\n",
					limited: true,
				},
				{
					name:    "line_limit",
					gateway: config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxLines: 2},
					wire:    strings.Repeat(": keepalive\n", 3) + "\n",
					limited: true,
				},
				{
					name:    "event_larger_than_individual_line_limit",
					gateway: config.GatewayConfig{MaxLineSize: 128, SSEEventMaxBytes: 1024},
					wire:    strings.Repeat(": "+strings.Repeat("x", 30)+"\n", 8) + "\n",
				},
				{
					name:    "line_limit_above_default",
					gateway: config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxLines: defaultSSEEventMaxLines + 1},
					wire:    strings.Repeat(": keepalive\n", defaultSSEEventMaxLines+1) + "\n",
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					body := filter.wrap(io.NopCloser(strings.NewReader(tc.wire)), &config.Config{Gateway: tc.gateway})
					defer func() { require.NoError(t, body.Close()) }()
					output, err := io.ReadAll(body)
					if tc.limited {
						require.ErrorIs(t, err, errSSETransportLimit)
						return
					}
					require.NoError(t, err)
					require.Equal(t, tc.wire, string(output))
				})
			}
		})
	}
}

func TestGrokSSEPrefiltersDiscardIncompleteFrameOnTransportLimit(t *testing.T) {
	completedFrame := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n"
	cases := []struct {
		name       string
		wrap       func(io.ReadCloser, *config.Config) io.ReadCloser
		gateway    config.GatewayConfig
		wire       string
		wantPrefix string
		forbid     []string
	}{
		{
			name: "billing_ping/event_lines",
			wrap: func(source io.ReadCloser, cfg *config.Config) io.ReadCloser {
				return newGrokResponsesBillingPingFilterBody(source, &Account{Platform: PlatformGrok}, cfg.Gateway.MaxLineSize, cfg)
			},
			gateway:    config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxLines: 2},
			wire:       completedFrame + "event: ping\n: keepalive1\n: keepalive2\n\n",
			wantPrefix: completedFrame,
			forbid:     []string{"event: ping", ": keepalive1", ": ping\n\n", "[DONE]"},
		},
		{
			name: "billing_ping/event_bytes",
			wrap: func(source io.ReadCloser, cfg *config.Config) io.ReadCloser {
				return newGrokResponsesBillingPingFilterBody(source, &Account{Platform: PlatformGrok}, cfg.Gateway.MaxLineSize, cfg)
			},
			gateway:    config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxBytes: 128},
			wire:       completedFrame + "event: ping\n: " + strings.Repeat("a", 60) + "\n: " + strings.Repeat("b", 80) + "\n\n",
			wantPrefix: completedFrame,
			forbid:     []string{"event: ping", strings.Repeat("a", 60), ": ping\n\n", "[DONE]"},
		},
		{
			name: "billing_ping/oversized_line",
			wrap: func(source io.ReadCloser, cfg *config.Config) io.ReadCloser {
				return newGrokResponsesBillingPingFilterBody(source, &Account{Platform: PlatformGrok}, cfg.Gateway.MaxLineSize, cfg)
			},
			gateway:    config.GatewayConfig{MaxLineSize: 64},
			wire:       "event: ping\ndata: {\"type\":\"ping\",\"pad\":\"" + strings.Repeat("x", 128) + "\"}\n\n",
			wantPrefix: "",
			forbid:     []string{"event: ping", ": ping\n\n", "[DONE]"},
		},
		{
			name: "client_tools/event_lines",
			wrap: func(source io.ReadCloser, cfg *config.Config) io.ReadCloser {
				return newGrokResponsesClientToolStreamBody(source, apicompat.ResponsesClientToolMapping{}, cfg.Gateway.MaxLineSize, cfg)
			},
			gateway:    config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxLines: 2},
			wire:       "event: response.output_item.added\n: keepalive1\n: keepalive2\n\n",
			wantPrefix: "",
			forbid:     []string{"event: response.output_item.added", ": keepalive1", "[DONE]"},
		},
		{
			name: "client_tools/event_bytes",
			wrap: func(source io.ReadCloser, cfg *config.Config) io.ReadCloser {
				return newGrokResponsesClientToolStreamBody(source, apicompat.ResponsesClientToolMapping{}, cfg.Gateway.MaxLineSize, cfg)
			},
			gateway:    config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxBytes: 96},
			wire:       "event: response.function_call_arguments.delta\n: " + strings.Repeat("z", 80) + "\n\n",
			wantPrefix: "",
			forbid:     []string{"event: response.function_call_arguments.delta", "[DONE]"},
		},
		{
			name: "client_tools/oversized_line",
			wrap: func(source io.ReadCloser, cfg *config.Config) io.ReadCloser {
				return newGrokResponsesClientToolStreamBody(source, apicompat.ResponsesClientToolMapping{}, cfg.Gateway.MaxLineSize, cfg)
			},
			gateway:    config.GatewayConfig{MaxLineSize: 64},
			wire:       "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"pad\":\"" + strings.Repeat("x", 128) + "\"}\n\n",
			wantPrefix: "",
			forbid:     []string{"event: response.output_item.added", "[DONE]"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.wrap(io.NopCloser(strings.NewReader(tc.wire)), &config.Config{Gateway: tc.gateway})
			defer func() { require.NoError(t, body.Close()) }()
			output, err := io.ReadAll(body)
			require.ErrorIs(t, err, errSSETransportLimit)
			require.Equal(t, tc.wantPrefix, string(output))
			for _, forbidden := range tc.forbid {
				require.NotContains(t, string(output), forbidden)
			}
		})
	}
}
