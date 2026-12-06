package handler

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// V07-T12E：与上游 v0.4.6 一致的 pinned 语义，行为固化，非缺陷。
//
// 1) 组内账号声明了 model_mapping 时，BuildGroupConfiguredCodexModelsManifest 先命中并直接返回
//    本地别名目录，pinned 固定账号配置不生效，上游零请求。
// 2) pinned 分支先于 ResolveCodexModelsManifestGroupID 执行：固定账号命中时直接返回，
//    不会把请求重定向到渠道桥接的文本编排分组。

// t12eGroupRecordingRepo 记录账号仓储被按哪些分组查询，用于判断是否打到了重定向目标分组。
type t12eGroupRecordingRepo struct {
	codexModelsFailoverAccountRepo
	mu       sync.Mutex
	groupIDs []int64
}

func (r *t12eGroupRecordingRepo) record(groupID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.groupIDs = append(r.groupIDs, groupID)
}

func (r *t12eGroupRecordingRepo) queriedGroups() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.groupIDs...)
}

func (r *t12eGroupRecordingRepo) ListSchedulableByGroupID(ctx context.Context, groupID int64) ([]service.Account, error) {
	r.record(groupID)
	return r.codexModelsFailoverAccountRepo.ListSchedulableByGroupID(ctx, groupID)
}

func (r *t12eGroupRecordingRepo) ListByGroup(ctx context.Context, groupID int64) ([]service.Account, error) {
	r.record(groupID)
	return r.codexModelsFailoverAccountRepo.ListByGroup(ctx, groupID)
}

// ListSchedulableByGroupIDAndPlatform 是调度器按分组取账号的入口；重定向后的调度会经过这里。
func (r *t12eGroupRecordingRepo) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]service.Account, error) {
	r.record(groupID)
	return r.codexModelsFailoverAccountRepo.ListSchedulableByPlatform(ctx, platform)
}

// TestCodexModelsT12EConfiguredMappingBeatsPinnedAccounts 固化：组内任一账号有 model_mapping 时，
// 即使分组配置了 pinned 固定账号，也由本地别名目录先命中，pinned 上游零请求。
func TestCodexModelsT12EConfiguredMappingBeatsPinnedAccounts(t *testing.T) {
	// 账号 1：组内非固定账号，声明别名映射，是本地目录的唯一来源。
	mapped := newPinnedCodexAccount(1, service.StatusActive, true, false)
	mapped.Credentials["model_mapping"] = map[string]any{"t12e-alias-a": "gpt-5.5"}
	// 账号 2：固定账号，无 model_mapping；若 pinned 分支生效，上游会返回 pinned-only 并被调用。
	pinned := newPinnedCodexAccount(2, service.StatusActive, true, false)
	accounts := []service.Account{mapped, pinned}
	upstream := &codexModelsPinnedHTTPUpstream{bodies: map[int64]string{
		2: `{"models":[{"slug":"pinned-only"}]}`,
	}}
	handler := newPinnedCodexTestHandler(accounts, upstream, 3)
	group := &service.Group{
		ID:       91,
		Platform: service.PlatformOpenAI,
		CodexModelsManifestConfig: service.GroupCodexModelsManifestConfig{
			Enabled:    true,
			AccountIDs: []int64{2},
		},
	}

	recorder := performCodexModelsRequestForGroup(t, handler, group, "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, []string{"t12e-alias-a"}, codexHandlerManifestSlugs(t, recorder),
		"组内账号有 model_mapping 时直接返回本地别名目录，pinned 配置不生效")
	require.NotContains(t, recorder.Body.String(), "pinned-only")
	require.Empty(t, upstream.accountIDs(), "configured 分支命中后 pinned 上游必须零请求")
}

// TestCodexModelsT12EPinnedHitSkipsManifestGroupRedirect 固化：pinned 命中时不再调用
// ResolveCodexModelsManifestGroupID，因此不会查询渠道桥接的重定向目标分组。
// 对照组（关闭 pinned）证明同一渠道配置下重定向确实会查询目标分组，避免用例空转。
func TestCodexModelsT12EPinnedHitSkipsManifestGroupRedirect(t *testing.T) {
	const groupID = int64(92)
	const orchestratorGroupID = int64(9293)

	// 渠道桥接：分组 92 的 gpt-5.6 映射到图片模型，并指定文本编排分组 9293，
	// 满足 ResolveCodexModelsManifestGroupID 的重定向条件。
	bridgeChannel := service.Channel{
		ID:       1,
		Name:     "t12e-bridge-channel",
		Status:   service.StatusActive,
		GroupIDs: []int64{groupID},
		ModelMapping: map[string]map[string]string{
			service.PlatformOpenAI: {"gpt-5.6": "gpt-image-2"},
		},
		FeaturesConfig: map[string]any{"codex_image_generation_bridge": map[string]any{
			service.PlatformOpenAI:  true,
			"orchestrator_group_id": orchestratorGroupID,
		}},
	}
	channelSvc := service.NewChannelService(&openAIWSUsageHandlerChannelRepoStub{
		channels:       []service.Channel{bridgeChannel},
		groupPlatforms: map[int64]string{groupID: service.PlatformOpenAI, orchestratorGroupID: service.PlatformOpenAI},
	}, nil, nil, nil)

	pinned := newPinnedCodexAccount(3, service.StatusActive, true, false)
	accounts := []service.Account{pinned}
	upstream := &codexModelsPinnedHTTPUpstream{bodies: map[int64]string{
		3: `{"models":[{"slug":"pinned-hit"}]}`,
	}}

	newHandler := func(repo service.AccountRepository, up service.HTTPUpstream) *OpenAIGatewayHandler {
		// 标准模式：调度器按分组读取账号，重定向目标分组才会在仓储读取中可见。
		cfg := &config.Config{RunMode: config.RunModeStandard}
		// 参数位次与 NewOpenAIGatewayService 签名一致：第 8 位 cfg、第 14 位 httpUpstream、第 18 位 channelService。
		gatewayService := service.NewOpenAIGatewayService(
			repo,
			nil, nil, nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil,
			up,
			nil, nil, nil, channelSvc, nil, nil, nil, nil,
		)
		return &OpenAIGatewayHandler{gatewayService: gatewayService, maxAccountSwitches: 3}
	}

	// 对照：关闭 pinned，走普通路径，必须查询重定向目标分组 9293。
	controlRepo := &t12eGroupRecordingRepo{codexModelsFailoverAccountRepo: codexModelsFailoverAccountRepo{accounts: accounts}}
	controlGroup := &service.Group{ID: groupID, Platform: service.PlatformOpenAI}
	controlUpstream := &codexModelsPinnedHTTPUpstream{bodies: upstream.bodies}
	controlRecorder := performCodexModelsRequestForGroup(t, newHandler(controlRepo, controlUpstream), controlGroup, "")
	require.Equal(t, http.StatusOK, controlRecorder.Code, controlRecorder.Body.String())
	require.Contains(t, controlRepo.queriedGroups(), orchestratorGroupID,
		"对照前置条件：关闭 pinned 时清单应重定向到文本编排分组")

	// 固定账号命中：不得查询重定向目标分组，且结果来自固定账号上游。
	pinnedRepo := &t12eGroupRecordingRepo{codexModelsFailoverAccountRepo: codexModelsFailoverAccountRepo{accounts: accounts}}
	group := &service.Group{
		ID:       groupID,
		Platform: service.PlatformOpenAI,
		CodexModelsManifestConfig: service.GroupCodexModelsManifestConfig{
			Enabled:    true,
			AccountIDs: []int64{3},
		},
	}
	pinnedUpstream := &codexModelsPinnedHTTPUpstream{bodies: upstream.bodies}
	recorder := performCodexModelsRequestForGroup(t, newHandler(pinnedRepo, pinnedUpstream), group, "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, []string{"pinned-hit"}, codexHandlerManifestSlugs(t, recorder))
	require.Equal(t, []int64{3}, pinnedUpstream.accountIDs(), "pinned 命中时固定账号上游必须被调用")
	require.NotContains(t, pinnedRepo.queriedGroups(), orchestratorGroupID,
		"pinned 分支先于 ResolveCodexModelsManifestGroupID 执行，命中时不得打重定向目标分组")
}
