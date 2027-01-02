package admin

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUpdateSettings_DocURLValidation(t *testing.T) {
	t.Run("accepts_valid_doc_urls", func(t *testing.T) {
		tests := []struct {
			name       string
			initial    string
			input      string
			wantStored string
		}{
			{
				name:       "empty_string_clears_doc_url",
				initial:    "https://old.example.com/docs",
				input:      "",
				wantStored: "",
			},
			{
				name:       "whitespace_only_clears_doc_url",
				initial:    "https://old.example.com/docs",
				input:      "   ",
				wantStored: "",
			},
			{
				name:       "https_url",
				input:      "https://docs.example.com",
				wantStored: "https://docs.example.com",
			},
			{
				name:       "uppercase_http_scheme",
				input:      "HTTP://example.com/docs",
				wantStored: "HTTP://example.com/docs",
			},
			{
				name:       "https_url_with_port_query_and_fragment",
				input:      "  https://docs.example.com:8443/guide?v=1#getting-started  ",
				wantStored: "https://docs.example.com:8443/guide?v=1#getting-started",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				stored := map[string]string{}
				if tt.initial != "" {
					stored[service.SettingKeyDocURL] = tt.initial
				}
				h, repo := newStepUpSwitchTestHandler(t, stored)

				rec := doUpdateSettings(t, h, map[string]any{"doc_url": tt.input}, nil)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, tt.wantStored, repo.values[service.SettingKeyDocURL])
			})
		}
	})

	t.Run("preserves_doc_url_when_omitted_in_partial_payload", func(t *testing.T) {
		h, repo := newStepUpSwitchTestHandler(t, map[string]string{
			service.SettingKeyDocURL: "https://docs.example.com",
		})

		rec := doUpdateSettings(t, h, map[string]any{"site_name": "Updated Site"}, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "https://docs.example.com", repo.values[service.SettingKeyDocURL])
	})

	t.Run("rejects_invalid_doc_urls_with_400", func(t *testing.T) {
		const preserved = "https://safe.example.com/docs"
		invalidCases := []struct {
			name  string
			input string
		}{
			{name: "javascript_scheme", input: "javascript:alert(1)"},
			{name: "mixed_case_javascript_scheme", input: "JaVaScRiPt:alert(1)"},
			{name: "data_scheme", input: "data:text/html,x"},
			{name: "data_html_script", input: "data:text/html,<script>alert(1)</script>"},
			{name: "vbscript_scheme", input: "vbscript:msgbox(1)"},
			{name: "file_scheme", input: "file:///etc/passwd"},
			{name: "ftp_scheme", input: "ftp://example.com"},
			{name: "http_missing_host", input: "http://"},
			{name: "https_missing_host", input: "https://"},
			{name: "http_empty_hostname_with_port", input: "http://:8080/docs"},
			{name: "http_path_only_no_host", input: "http:///docs"},
			{name: "http_opaque_without_slashes", input: "http:example.com"},
			{name: "protocol_relative_url", input: "//evil.example/docs"},
			{name: "relative_path", input: "/docs"},
			{name: "crlf_control_chars", input: "https://docs.example.com/a\r\nb"},
			{name: "trailing_newline_control_char", input: "https://docs.example.com\n"},
			{name: "nul_control_char", input: "https://docs.example.com/\x00"},
			{name: "tab_control_char_in_scheme", input: "java\tscript:alert(1)"},
		}

		for _, tc := range invalidCases {
			t.Run(tc.name, func(t *testing.T) {
				h, repo := newStepUpSwitchTestHandler(t, map[string]string{
					service.SettingKeyDocURL: preserved,
				})

				rec := doUpdateSettings(t, h, map[string]any{"doc_url": tc.input}, nil)
				require.Equal(t, http.StatusBadRequest, rec.Code, "input=%q body=%s", tc.input, rec.Body.String())

				var resp response.Response
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
				require.Equal(t, http.StatusBadRequest, resp.Code)
				require.Equal(t, "Doc URL must be an absolute http(s) URL", resp.Message)
				require.Equal(t, preserved, repo.values[service.SettingKeyDocURL], "invalid doc_url must not overwrite saved setting")
			})
		}
	})
}
