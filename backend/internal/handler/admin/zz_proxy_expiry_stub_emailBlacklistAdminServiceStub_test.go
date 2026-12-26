//go:build unit

package admin

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// stubs for emailBlacklistAdminServiceStub: fake predates AdminService.RestoreAccountProxy; not exercised by its tests.

func (s *emailBlacklistAdminServiceStub) RestoreAccountProxy(_ context.Context, _ int64) (*service.Account, error) {
	return nil, nil
}
