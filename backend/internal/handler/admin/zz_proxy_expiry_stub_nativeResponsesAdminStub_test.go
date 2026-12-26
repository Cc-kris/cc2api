package admin

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// stubs for nativeResponsesAdminStub: fake predates AdminService.RestoreAccountProxy; not exercised by its tests.

func (s *nativeResponsesAdminStub) RestoreAccountProxy(_ context.Context, _ int64) (*service.Account, error) {
	return nil, nil
}
