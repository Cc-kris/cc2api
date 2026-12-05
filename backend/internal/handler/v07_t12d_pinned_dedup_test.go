package handler

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// V07-T12D: pinned accounts that failed during the pinned pass must not be
// fetched again when the request falls back to the scheduler.
func TestCodexModelsPinnedFallbackDoesNotRefetchFailedPinnedAccounts(t *testing.T) {
	// 固定账号 1、2 都返回 500（可重试）。账号 1 调度优先级最高，修复前调度器会再次拉取它。
	// 账号 3 未固定、健康，应由调度器回退返回。
	accounts := []service.Account{
		newPinnedCodexAccount(1, service.StatusActive, true, false),
		newPinnedCodexAccount(2, service.StatusActive, true, false),
		newPinnedCodexAccount(3, service.StatusActive, true, false),
	}
	upstream := &codexModelsPinnedHTTPUpstream{
		statuses: map[int64]int{1: http.StatusInternalServerError, 2: http.StatusInternalServerError},
		bodies:   map[int64]string{3: `{"models":[{"slug":"from-scheduler-3"}]}`},
	}
	handler := newPinnedCodexTestHandler(accounts, upstream, 3)
	group := &service.Group{
		ID:       91,
		Platform: service.PlatformOpenAI,
		CodexModelsManifestConfig: service.GroupCodexModelsManifestConfig{
			Enabled:             true,
			AccountIDs:          []int64{1, 2},
			FallbackToScheduler: true,
		},
	}

	recorder := performCodexModelsRequestForGroup(t, handler, group, "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, []string{"from-scheduler-3"}, codexHandlerManifestSlugs(t, recorder))
	// 1、2 各只在固定阶段被拉取一次，回退阶段不再重复；3 只由调度器拉取一次。
	require.Equal(t, []int64{1, 2, 3}, upstream.accountIDs())
}

// V07-T12D: when the scheduler has nothing left after the pinned failures, the
// request ends with the upstream error mapping and no account is dialed twice.
func TestCodexModelsPinnedFallbackExhaustedDialsEachAccountOnce(t *testing.T) {
	accounts := []service.Account{
		newPinnedCodexAccount(1, service.StatusActive, true, false),
		newPinnedCodexAccount(2, service.StatusActive, true, false),
	}
	upstream := &codexModelsPinnedHTTPUpstream{
		statuses: map[int64]int{1: http.StatusInternalServerError, 2: http.StatusInternalServerError},
	}
	handler := newPinnedCodexTestHandler(accounts, upstream, 3)
	group := &service.Group{
		ID:       92,
		Platform: service.PlatformOpenAI,
		CodexModelsManifestConfig: service.GroupCodexModelsManifestConfig{
			Enabled:             true,
			AccountIDs:          []int64{1, 2},
			FallbackToScheduler: true,
		},
	}

	recorder := performCodexModelsRequestForGroup(t, handler, group, "")
	// 与 TestCodexModelsReturnsLastUpstreamErrorWhenAccountsAreExhausted 一致：耗尽时按上游错误映射为 502。
	require.Equal(t, http.StatusBadGateway, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "upstream error 500")
	require.Equal(t, []int64{1, 2}, upstream.accountIDs())
}
