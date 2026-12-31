package googleapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHTTPStatusToGoogleStatus(t *testing.T) {
	tests := []struct {
		code int
		want string
	}{
		{http.StatusBadRequest, "INVALID_ARGUMENT"},
		{http.StatusUnauthorized, "UNAUTHENTICATED"},
		{http.StatusForbidden, "PERMISSION_DENIED"},
		{http.StatusNotFound, "NOT_FOUND"},
		{http.StatusRequestTimeout, "DEADLINE_EXCEEDED"},
		{http.StatusTooManyRequests, "RESOURCE_EXHAUSTED"},
		{499, "CANCELLED"},
		{http.StatusServiceUnavailable, "INTERNAL"},
		{http.StatusGatewayTimeout, "INTERNAL"},
		{http.StatusInternalServerError, "INTERNAL"},
		{http.StatusTeapot, "UNKNOWN"},
	}
	for _, tt := range tests {
		require.Equal(t, tt.want, HTTPStatusToGoogleStatus(tt.code), "code=%d", tt.code)
	}
}
