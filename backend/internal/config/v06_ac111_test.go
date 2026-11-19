package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestV06AC111MinOutputTokensConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        int
	}{
		{name: "default", value: "", want: 128},
		{name: "minimum", value: "16", want: 16},
		{name: "below minimum", value: "15"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetViperWithJWTSecret(t)
			t.Setenv("GATEWAY_MIN_OUTPUT_TOKENS", tc.value)
			cfg, err := Load()
			if tc.want == 0 {
				require.ErrorContains(t, err, "gateway.min_output_tokens must be at least 16")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.Gateway.MinOutputTokens)
		})
	}
}
