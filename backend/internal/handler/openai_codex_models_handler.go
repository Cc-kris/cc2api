package handler

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// CodexModels serves the live capability manifest used by Codex Desktop.
//
// Groups with explicit account model mappings are generated locally; otherwise
// ChatGPT manifests are proxied verbatim and custom API key manifests receive
// provider-compatibility normalization plus short-lived caching. OpenAI groups
// additionally apply the fork's retired-model filter and manifest-group
// redirection; Grok groups keep the passthrough manifest.
func (h *OpenAIGatewayHandler) CodexModels(c *gin.Context) {
	if c.Request.Context().Err() != nil {
		return
	}
	apiKey, ok := servermiddleware.GetAPIKeyFromContext(c)
	if !ok || apiKey.Group == nil {
		h.errorResponse(c, http.StatusUnauthorized, "invalid_request_error", "API key group is required")
		return
	}
	switch apiKey.Group.Platform {
	case service.PlatformOpenAI, service.PlatformGrok, service.PlatformComposite:
	default:
		h.errorResponse(c, http.StatusNotFound, "not_found_error", "Codex models manifest is only available for OpenAI-compatible groups")
		return
	}

	ifNoneMatch := c.GetHeader("If-None-Match")
	configuredManifest, configured, err := h.gatewayService.BuildGroupConfiguredCodexModelsManifest(
		c.Request.Context(),
		apiKey.Group,
		ifNoneMatch,
	)
	if err != nil {
		if c.Request.Context().Err() != nil {
			return
		}
		kind := "api_error"
		if apiKey.Group.Platform == service.PlatformComposite {
			kind = "server_error"
		}
		h.errorResponse(c, http.StatusInternalServerError, kind, "Failed to build Codex models manifest")
		return
	}
	if configured {
		writeCodexModelsManifestResponse(c, configuredManifest)
		return
	}

	// 固定账号分支：开启后只用选定账号拉取 manifest，不经过调度器；
	// 全部不可用/全部失败时按 FallbackToScheduler 决定回退调度器或返回错误。
	// 调度器回退前已在固定账号上失败的 ID；回退循环据此排除，同一请求内不重复拉取。
	failedAccountIDs := make(map[int64]struct{})
	var lastUpstreamErr error
	switchCount := 0
	if apiKey.Group.Platform == service.PlatformOpenAI &&
		apiKey.Group.CodexModelsManifestConfig.Enabled &&
		len(apiKey.Group.CodexModelsManifestConfig.AccountIDs) > 0 {
		pinnedManifest, pinnedAccount, pinnedFailedIDs, pinnedErr := h.gatewayService.FetchPinnedCodexModelsManifestTracked(
			c.Request.Context(),
			apiKey.Group,
			c.Query("client_version"),
		)
		if pinnedErr != nil {
			if c.Request.Context().Err() != nil {
				return
			}
			if !apiKey.Group.CodexModelsManifestConfig.FallbackToScheduler {
				if errors.Is(pinnedErr, service.ErrNoPinnedCodexModelsAccounts) {
					h.errorResponse(c, http.StatusServiceUnavailable, "upstream_error", "No available pinned OpenAI accounts")
					return
				}
				h.errorResponse(c, infraerrors.Code(pinnedErr), "upstream_error", infraerrors.Message(pinnedErr))
				return
			}
			// 回退开启：跌入下方调度器循环，并排除本次已在固定账号上失败的 ID。
			// 与上游一致：固定账号的上游错误不写入 lastUpstreamErr。调度器耗尽时仍返回
			// 503「No available compatible accounts」，避免客户端可见状态码从 503 变成 502。
			for _, id := range pinnedFailedIDs {
				failedAccountIDs[id] = struct{}{}
			}
		} else {
			// 让 ops 错误日志携带实际拉取成功的首个固定账号。
			setOpsSelectedAccount(c, pinnedAccount.ID, pinnedAccount.Platform)
			// 与调度分支一致：OpenAI 的 ETag 在退役过滤之后才最终确定，因此不让
			// Merge 提前按过滤前的 ETag 做 304 判定。
			mergeIfNoneMatch := ifNoneMatch
			if apiKey.Group.Platform == service.PlatformOpenAI {
				mergeIfNoneMatch = ""
			}
			if err := h.gatewayService.MergeGroupConfiguredCodexModels(c.Request.Context(), apiKey.Group, pinnedManifest, mergeIfNoneMatch); err != nil {
				h.errorResponse(c, http.StatusInternalServerError, "api_error", "Failed to build Codex models manifest")
				return
			}
			if c.Request.Context().Err() != nil {
				return
			}
			if apiKey.Group.Platform == service.PlatformOpenAI && !pinnedManifest.NotModified {
				h.writeRetirementFilteredCodexModelsManifest(c, apiKey.GroupID, pinnedManifest, ifNoneMatch)
				return
			}
			writeCodexModelsManifestResponse(c, pinnedManifest)
			return
		}
	}

	manifestGroupID := apiKey.GroupID
	if apiKey.Group.Platform == service.PlatformOpenAI {
		manifestGroupID, err = h.gatewayService.ResolveCodexModelsManifestGroupID(c.Request.Context(), apiKey.GroupID)
		if err != nil {
			h.errorResponse(c, http.StatusServiceUnavailable, "configuration_error", "Codex models manifest configuration is unavailable")
			return
		}
	}

	maxAccountSwitches := h.maxAccountSwitches
	if maxAccountSwitches <= 0 {
		maxAccountSwitches = 3
	}
	for {
		var account *service.Account
		var release func()
		var selectErr error
		if apiKey.Group.Platform == service.PlatformGrok {
			selection, _, err := h.gatewayService.SelectAccountWithSchedulerForCapability(
				c.Request.Context(), manifestGroupID, "", "", "", failedAccountIDs,
				service.OpenAIUpstreamTransportHTTPSSE, service.OpenAIEndpointCapabilityResponses,
				false, false, false, service.PlatformGrok,
			)
			selectErr = err
			if selection != nil {
				account = selection.Account
				release = selection.ReleaseFunc
			}
		} else {
			account, selectErr = h.gatewayService.SelectAccountForModelWithExclusions(c.Request.Context(), manifestGroupID, "", "", failedAccountIDs)
		}
		if selectErr != nil {
			if c.Request.Context().Err() != nil {
				return
			}
			if lastUpstreamErr != nil {
				h.errorResponse(c, infraerrors.Code(lastUpstreamErr), "upstream_error", infraerrors.Message(lastUpstreamErr))
				return
			}
			h.errorResponse(c, http.StatusServiceUnavailable, "upstream_error", "No available compatible accounts")
			return
		}
		// 让 ops 错误日志携带实际选中的上游账号，便于定位失效账号（#4544）。
		setOpsSelectedAccount(c, account.ID, account.Platform)

		// OpenAI 分组的清单要按分组账号过滤退役模型并重算 ETag（V02-T18），所以不把客户端的
		// If-None-Match 转给上游：上游 304 时网关拿不到 body，无法判断过滤后的内容是否变化。
		// 条件请求改在网关这一侧按最终 ETag 判断。Grok 分组保持原样透传。
		upstreamIfNoneMatch := ifNoneMatch
		if apiKey.Group.Platform == service.PlatformOpenAI || apiKey.Group.Platform == service.PlatformComposite {
			upstreamIfNoneMatch = ""
		}
		manifest, fetchErr := h.gatewayService.FetchCodexModelsManifest(c.Request.Context(), account, c.Query("client_version"), upstreamIfNoneMatch)
		if release != nil {
			release()
		}
		if fetchErr != nil {
			if c.Request.Context().Err() != nil {
				return
			}
			if service.IsRetryableCodexModelsManifestError(fetchErr) && switchCount < maxAccountSwitches {
				failedAccountIDs[account.ID] = struct{}{}
				switchCount++
				lastUpstreamErr = fetchErr
				continue
			}
			h.errorResponse(c, infraerrors.Code(fetchErr), "upstream_error", infraerrors.Message(fetchErr))
			return
		}

		if err := h.gatewayService.CompleteAPIKeyCodexModelsManifestForClient(manifest, account); err != nil {
			if c.Request.Context().Err() != nil {
				return
			}
			h.errorResponse(c, http.StatusInternalServerError, "api_error", "Failed to complete Codex models manifest")
			return
		}
		if err := h.gatewayService.FilterRemoteCodexModelsManifestByAccountMapping(manifest, account, apiKey.Group); err != nil {
			if c.Request.Context().Err() != nil {
				return
			}
			h.errorResponse(c, http.StatusInternalServerError, "api_error", "Failed to filter Codex models manifest")
			return
		}
		// OpenAI 的 ETag 在退役过滤之后才最终确定，因此这里不让 Merge 提前做 304 判定。
		mergeIfNoneMatch := ifNoneMatch
		if apiKey.Group.Platform == service.PlatformOpenAI {
			mergeIfNoneMatch = ""
		}
		if err := h.gatewayService.MergeGroupConfiguredCodexModels(c.Request.Context(), apiKey.Group, manifest, mergeIfNoneMatch); err != nil {
			if c.Request.Context().Err() != nil {
				return
			}
			h.errorResponse(c, http.StatusInternalServerError, "api_error", "Failed to build Codex models manifest")
			return
		}
		if c.Request.Context().Err() != nil {
			return
		}

		if apiKey.Group.Platform == service.PlatformOpenAI && !manifest.NotModified {
			h.writeRetirementFilteredCodexModelsManifest(c, manifestGroupID, manifest, ifNoneMatch)
			return
		}

		writeCodexModelsManifestResponse(c, manifest)
		return
	}
}

// writeRetirementFilteredCodexModelsManifest writes an OpenAI Codex manifest
// after removing models retired for the group's current account pool. The ETag
// is computed from the filtered body, so a client's If-None-Match only yields
// 304 when it matches the post-filter representation.
func (h *OpenAIGatewayHandler) writeRetirementFilteredCodexModelsManifest(
	c *gin.Context,
	groupID *int64,
	manifest *service.CodexModelsManifest,
	ifNoneMatch string,
) {
	body, changed := h.gatewayService.FilterRetiredCodexModelsManifest(c.Request.Context(), groupID, manifest.Body)
	etag := manifest.ETag
	if changed || etag == "" {
		etag = service.CodexModelsManifestETag(body)
	}
	c.Header("ETag", etag)
	if service.CodexModelsManifestETagMatches(ifNoneMatch, etag) {
		c.Status(http.StatusNotModified)
		c.Writer.WriteHeaderNow()
		return
	}
	c.Data(http.StatusOK, "application/json", body)
}

func writeCodexModelsManifestResponse(c *gin.Context, manifest *service.CodexModelsManifest) {
	if manifest == nil {
		c.Status(http.StatusInternalServerError)
		c.Writer.WriteHeaderNow()
		return
	}
	if manifest.ETag != "" {
		c.Header("ETag", manifest.ETag)
	}
	if manifest.NotModified {
		c.Status(http.StatusNotModified)
		c.Writer.WriteHeaderNow()
		return
	}
	c.Data(http.StatusOK, "application/json", manifest.Body)
}
