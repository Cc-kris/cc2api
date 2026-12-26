//go:build unit

package service

import (
	"context"
	"math"
	"net/http"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestValidateCreateAPIKeyRequestNumericLimits(t *testing.T) {
	positiveExpiry := 1
	require.NoError(t, validateCreateAPIKeyRequest(CreateAPIKeyRequest{
		Quota: 0, RateLimit5h: 0, RateLimit1d: 0, RateLimit7d: 0,
	}))
	require.NoError(t, validateCreateAPIKeyRequest(CreateAPIKeyRequest{
		Quota: 1e100, RateLimit5h: 1e100, RateLimit1d: 10, RateLimit7d: 50, ExpiresInDays: &positiveExpiry,
	}))
	require.NoError(t, validateCreateAPIKeyRequest(CreateAPIKeyRequest{}))

	limitTests := []struct {
		name string
		req  CreateAPIKeyRequest
	}{
		{name: "negative quota", req: CreateAPIKeyRequest{Quota: -1}},
		{name: "nan quota", req: CreateAPIKeyRequest{Quota: math.NaN()}},
		{name: "pos inf quota", req: CreateAPIKeyRequest{Quota: math.Inf(1)}},
		{name: "neg inf quota", req: CreateAPIKeyRequest{Quota: math.Inf(-1)}},
		{name: "negative 5h", req: CreateAPIKeyRequest{RateLimit5h: -0.01}},
		{name: "nan 1d", req: CreateAPIKeyRequest{RateLimit1d: math.NaN()}},
		{name: "neg inf 7d", req: CreateAPIKeyRequest{RateLimit7d: math.Inf(-1)}},
	}
	for _, tt := range limitTests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateCreateAPIKeyRequest(tt.req)
			require.ErrorIs(t, err, ErrAPIKeyLimitInvalid)
			appErr := infraerrors.FromError(err)
			require.Equal(t, int32(http.StatusBadRequest), appErr.Code)
			require.Equal(t, "API_KEY_LIMIT_INVALID", appErr.Reason)
		})
	}

	for _, days := range []int{0, -1, -30} {
		d := days
		err := validateCreateAPIKeyRequest(CreateAPIKeyRequest{ExpiresInDays: &d})
		require.ErrorIs(t, err, ErrAPIKeyExpiryInvalid)
		appErr := infraerrors.FromError(err)
		require.Equal(t, int32(http.StatusBadRequest), appErr.Code)
		require.Equal(t, "API_KEY_EXPIRY_INVALID", appErr.Reason)
	}
}

func TestValidateUpdateAPIKeyRequestNumericLimits(t *testing.T) {
	zero, large, negative, nan, posInf, negInf := 0.0, 1e100, -1.0, math.NaN(), math.Inf(1), math.Inf(-1)
	require.NoError(t, validateUpdateAPIKeyRequest(UpdateAPIKeyRequest{}))
	require.NoError(t, validateUpdateAPIKeyRequest(UpdateAPIKeyRequest{
		Quota: &zero, RateLimit5h: &zero, RateLimit1d: &zero, RateLimit7d: &large,
	}))
	// AC177: negative finite quota is allowed on update and normalized to 0 (unlimited).
	require.NoError(t, validateUpdateAPIKeyRequest(UpdateAPIKeyRequest{Quota: &negative}))

	for _, req := range []UpdateAPIKeyRequest{
		{Quota: &nan},
		{Quota: &posInf},
		{Quota: &negInf},
		{RateLimit5h: &nan},
		{RateLimit1d: &posInf},
		{RateLimit7d: &negInf},
		{RateLimit7d: &negative},
	} {
		err := validateUpdateAPIKeyRequest(req)
		require.ErrorIs(t, err, ErrAPIKeyLimitInvalid)
		appErr := infraerrors.FromError(err)
		require.Equal(t, int32(http.StatusBadRequest), appErr.Code)
		require.Equal(t, "API_KEY_LIMIT_INVALID", appErr.Reason)
	}
}

func TestAPIKeyServiceCreateAndUpdateRejectInvalidLimitsBeforeRepoAccess(t *testing.T) {
	svc := &APIKeyService{}

	_, err := svc.Create(context.Background(), 1, CreateAPIKeyRequest{Name: "k", Quota: -5})
	require.ErrorIs(t, err, ErrAPIKeyLimitInvalid)

	zeroDays := 0
	_, err = svc.Create(context.Background(), 1, CreateAPIKeyRequest{Name: "k", ExpiresInDays: &zeroDays})
	require.ErrorIs(t, err, ErrAPIKeyExpiryInvalid)

	nan := math.NaN()
	_, err = svc.Update(context.Background(), 1, 1, UpdateAPIKeyRequest{RateLimit1d: &nan})
	require.ErrorIs(t, err, ErrAPIKeyLimitInvalid)
}
