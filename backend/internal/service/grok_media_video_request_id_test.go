package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGrokT25VideoRequestIDExtraction(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"nine digit numeric id keeps digits", `{"id":123456789,"status":"pending"}`, "123456789"},
		{"request_id wins over id", `{"request_id":"req-1","id":"other"}`, "req-1"},
		{"blank request_id falls through and value is trimmed", `{"request_id":"   ","id":" task-9 "}`, "task-9"},
		{"blank string falls through to numeric id", `{"request_id":"","id":123456789}`, "123456789"},
		{"nested data id", `{"data":{"id":"nested-1"}}`, "nested-1"},
		{"nested video id", `{"video":{"id":"v-1"}}`, "v-1"},
		{"invalid json yields empty", `{"id":`, ""},
		{"empty body yields empty", ``, ""},
		{"no id fields yields empty", `{"status":"pending"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, extractGrokMediaVideoRequestID([]byte(tc.body)))
		})
	}
}
