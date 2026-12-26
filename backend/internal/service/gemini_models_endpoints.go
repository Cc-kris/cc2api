package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/gemini"
	"github.com/Wei-Shaw/sub2api/internal/pkg/googleapi"
)

// Vertex 服务账号的 Gemini 模型目录同步。
//
// 列表来自 Google 发布方接口 v1beta1 publishers/google/models，只有该版本支持 pageSize 与 pageToken。
// 区域端点还会列出 Gemma、Veo、AutoML 等模型花园条目，只保留 publishers/google/models/gemini-* 条目。
// 列表接口不接受 API Key，API Key 账号的同步结果为 unsupported。

const (
	vertexPublisherModelsPageSize    = 300
	vertexPublisherModelsMaxPages    = 20
	vertexGooglePublisherModelPrefix = "publishers/google/models/"
)

// buildVertexPublisherModelsURL 构造发布方模型列表地址。location 为空时使用默认区域，非法区域返回错误。
func buildVertexPublisherModelsURL(location, pageToken string) (string, error) {
	location = strings.TrimSpace(location)
	if location == "" {
		location = vertexDefaultLocation
	}
	if !vertexLocationPattern.MatchString(location) {
		return "", fmt.Errorf("invalid vertex location: %s", location)
	}
	host := location + "-aiplatform.googleapis.com"
	if location == "global" {
		host = vertexGlobalHost
	}
	query := url.Values{"pageSize": []string{strconv.Itoa(vertexPublisherModelsPageSize)}}
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	return fmt.Sprintf("https://%s/v1beta1/publishers/google/models?%s", host, query.Encode()), nil
}

// listVertexGeminiPublisherModels 按区域分页读取发布方模型列表，返回去重排序后的 gemini- 模型 ID。
//
// fetchPage 负责发送单页请求并处理非 2xx 响应，返回该页的响应体；它返回的错误原样向上透出，
// 因此中途页的状态码保持上游原值，调用方不会据此回退到内置列表。
// 以下情况返回错误：页数超过 vertexPublisherModelsMaxPages、nextPageToken 重复（循环分页）、
// 响应不是合法 JSON，以及全部页合计没有任何 gemini- 模型（空目录）。
func listVertexGeminiPublisherModels(location string, fetchPage func(page int, listURL string) ([]byte, error)) ([]string, error) {
	models := make([]string, 0)
	seenTokens := make(map[string]struct{})
	pageToken := ""
	for page := 0; page < vertexPublisherModelsMaxPages; page++ {
		listURL, err := buildVertexPublisherModelsURL(location, pageToken)
		if err != nil {
			return nil, newUpstreamModelSyncConfigError("Invalid Vertex location", err)
		}
		body, err := fetchPage(page, listURL)
		if err != nil {
			return nil, err
		}
		var response struct {
			PublisherModels []struct {
				Name string `json:"name"`
			} `json:"publisherModels"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, newUpstreamModelSyncUpstreamError("Upstream model list response was not valid JSON", err)
		}
		for _, entry := range response.PublisherModels {
			name := strings.TrimSpace(entry.Name)
			if !strings.HasPrefix(name, vertexGooglePublisherModelPrefix) {
				continue
			}
			modelID := strings.TrimPrefix(name, vertexGooglePublisherModelPrefix)
			if strings.HasPrefix(modelID, "gemini-") && len(modelID) > len("gemini-") {
				models = append(models, modelID)
			}
		}

		next := strings.TrimSpace(response.NextPageToken)
		if next == "" {
			if len(models) == 0 {
				return nil, newUpstreamModelSyncUpstreamError("Upstream returned no supported models", nil)
			}
			return dedupeAndSortModelIDs(models), nil
		}
		if _, repeated := seenTokens[next]; repeated {
			return nil, newUpstreamModelSyncUpstreamError("Upstream model list pagination repeated a page token", nil)
		}
		seenTokens[next] = struct{}{}
		pageToken = next
	}
	return nil, newUpstreamModelSyncUpstreamError(
		"Upstream model list pagination did not finish",
		fmt.Errorf("more than %d pages", vertexPublisherModelsMaxPages),
	)
}

// fetchVertexGeminiUpstreamModels 读取 Vertex 服务账号在默认区域可用的 Gemini 模型（同步用）。
func (s *AccountTestService) fetchVertexGeminiUpstreamModels(ctx context.Context, account *Account) ([]string, error) {
	if account.IsVertexAPIKey() {
		return nil, newUpstreamModelSyncUnsupportedError("Vertex API key accounts do not support upstream model listing", nil)
	}
	if _, err := parseVertexServiceAccountKey(account); err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Vertex service account credentials", err)
	}
	location := account.VertexLocation("")
	if _, err := buildVertexPublisherModelsURL(location, ""); err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Vertex location", err)
	}
	if s.geminiTokenProvider == nil {
		return nil, newUpstreamModelSyncConfigError("Gemini token provider is not configured", nil)
	}
	accessToken, err := s.geminiTokenProvider.GetAccessToken(ctx, account)
	if err != nil {
		return nil, newUpstreamModelSyncUpstreamError("Failed to get Vertex access token", err)
	}
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" {
		return nil, newUpstreamModelSyncConfigError("No Vertex access token is available", nil)
	}

	return listVertexGeminiPublisherModels(location, func(_ int, listURL string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
		if err != nil {
			return nil, newUpstreamModelSyncConfigError("Invalid Vertex model list URL", err)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+accessToken)
		return s.readVertexPublisherModelsPage(req, account)
	})
}

// readVertexPublisherModelsPage 发送单页请求并读取受限大小的响应体。非 2xx 返回带上游原始状态码的同步错误。
func (s *AccountTestService) readVertexPublisherModelsPage(req *http.Request, account *Account) ([]byte, error) {
	resp, err := s.doUpstreamModelsRequest(req, upstreamModelsProxyURL(account), account)
	if err != nil {
		return nil, newUpstreamModelSyncUpstreamError("Failed to request upstream model list", err)
	}
	defer func() { _ = resp.Body.Close() }()

	bodyLimit := resolveModelsListReadLimit(s.cfg)
	body, err := readUpstreamResponseBodyLimited(resp.Body, bodyLimit)
	if errors.Is(err, ErrUpstreamResponseBodyTooLarge) {
		return nil, newUpstreamModelSyncUpstreamError("Upstream model list response is too large", fmt.Errorf("response exceeds %d bytes: %w", bodyLimit, err))
	}
	if err != nil {
		return nil, newUpstreamModelSyncUpstreamError("Failed to read upstream model list", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, &UpstreamModelSyncError{
			Kind:       UpstreamModelSyncErrorUpstream,
			Message:    fmt.Sprintf("Upstream model list request failed with HTTP %d", resp.StatusCode),
			StatusCode: resp.StatusCode,
			Err:        fmt.Errorf("upstream model list returned HTTP %d", resp.StatusCode),
		}
	}
	return body, nil
}

// SelectAccountForModelsEndpoints 为模型列表与模型详情接口选择账号（GET /v1beta/models）。
//
// 优先级：API Key 账号（有 api_key）→ 不带 project_id 的 OAuth → ai_studio OAuth → Code Assist OAuth
// → 其他账号 → Vertex 服务账号 → Vertex API Key 账号。Vertex 账号排在所有 AI Studio 兼容账号之后，
// 混合分组始终由 AI Studio 兼容账号应答。同级账号按 priority、最近使用时间挑选。
func (s *GeminiMessagesCompatService) SelectAccountForModelsEndpoints(ctx context.Context, groupID *int64) (*Account, error) {
	accounts, err := s.listSchedulableAccountsOnce(ctx, groupID, PlatformGemini, true)
	if err != nil {
		return nil, fmt.Errorf("query accounts failed: %w", err)
	}
	if len(accounts) == 0 {
		return nil, errors.New("no available Gemini accounts")
	}

	var selected *Account
	for i := range accounts {
		acc := &accounts[i]
		if selected == nil {
			selected = acc
			continue
		}
		r1, r2 := modelsEndpointAccountRank(acc), modelsEndpointAccountRank(selected)
		if r1 != r2 {
			if r1 < r2 {
				selected = acc
			}
			continue
		}
		if acc.Priority < selected.Priority {
			selected = acc
		} else if acc.Priority == selected.Priority {
			switch {
			case acc.LastUsedAt == nil && selected.LastUsedAt != nil:
				selected = acc
			case acc.LastUsedAt != nil && selected.LastUsedAt == nil:
				// keep selected
			case acc.LastUsedAt == nil && selected.LastUsedAt == nil:
				if acc.Type == AccountTypeOAuth && selected.Type != AccountTypeOAuth {
					selected = acc
				}
			default:
				if acc.LastUsedAt.Before(*selected.LastUsedAt) {
					selected = acc
				}
			}
		}
	}
	return s.hydrateSelectedAccount(ctx, selected)
}

// modelsEndpointAccountRank 返回账号在模型接口选号中的排序值，越小越优先。
func modelsEndpointAccountRank(a *Account) int {
	if a == nil {
		return 999
	}
	switch a.Type {
	case AccountTypeAPIKey:
		if strings.TrimSpace(a.GetCredential("api_key")) != "" {
			return 0
		}
		return 9
	case AccountTypeOAuth:
		if strings.TrimSpace(a.GetCredential("project_id")) == "" {
			return 1
		}
		if strings.TrimSpace(a.GetCredential("oauth_type")) == "ai_studio" {
			return 2
		}
		return 3
	case AccountTypeServiceAccount:
		if a.IsVertexAPIKey() {
			return 12
		}
		return 11
	default:
		return 10
	}
}

// errGeminiModelsUpstreamStatus 表示发布方列表某页返回非 2xx，该页的原始响应已由 listVertexGeminiModels 保存。
var errGeminiModelsUpstreamStatus = errors.New("upstream model list returned non-2xx status")

// listVertexGeminiModels 在指定区域读取 Vertex 服务账号可用的 Gemini 模型。
// 任一页返回非 2xx 时 failure 为该页原始响应，modelIDs 与 err 为空。
func (s *GeminiMessagesCompatService) listVertexGeminiModels(ctx context.Context, account *Account, location string) (modelIDs []string, failure *UpstreamHTTPResult, err error) {
	if s.tokenProvider == nil {
		return nil, nil, errors.New("gemini token provider not configured")
	}
	accessToken, err := s.tokenProvider.GetAccessToken(ctx, account)
	if err != nil {
		return nil, nil, err
	}

	modelIDs, err = listVertexGeminiPublisherModels(location, func(_ int, listURL string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+accessToken)

		res, err := s.doGeminiModelsGET(req, account)
		if err != nil {
			return nil, err
		}
		if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
			failure = res
			return nil, errGeminiModelsUpstreamStatus
		}
		return res.Body, nil
	})
	if failure != nil {
		return nil, failure, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return modelIDs, nil, nil
}

// doGeminiModelsGET 发送模型接口请求并读取响应体。响应体上限取 gateway.models_list_read_max_bytes，超出时报错。
func (s *GeminiMessagesCompatService) doGeminiModelsGET(req *http.Request, account *Account) (*UpstreamHTTPResult, error) {
	var proxyURL string
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	bodyLimit := resolveModelsListReadLimit(s.cfg)
	body, err := readUpstreamResponseBodyLimited(resp.Body, bodyLimit)
	if errors.Is(err, ErrUpstreamResponseBodyTooLarge) {
		return nil, fmt.Errorf("upstream model list response exceeds %d bytes", bodyLimit)
	}
	if err != nil {
		return nil, err
	}
	return &UpstreamHTTPResult{
		StatusCode: resp.StatusCode,
		Headers:    http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       body,
	}, nil
}

// geminiModelsJSONResult 把网关生成的模型接口响应包装成 UpstreamHTTPResult，交给 handler 统一写出。
func geminiModelsJSONResult(status int, payload any) (*UpstreamHTTPResult, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return &UpstreamHTTPResult{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       body,
	}, nil
}

// geminiModelNotFoundResult 返回 Google 风格的 404 响应体，用于详情接口查不到模型。
func geminiModelNotFoundResult(model string) (*UpstreamHTTPResult, error) {
	return geminiModelsJSONResult(http.StatusNotFound, map[string]any{
		"error": map[string]any{
			"code":    http.StatusNotFound,
			"message": fmt.Sprintf("models/%s is not found", model),
			"status":  googleapi.HTTPStatusToGoogleStatus(http.StatusNotFound),
		},
	})
}

// ForwardListModels 返回 GET /v1beta/models 的 AI Studio 格式响应。
// AI Studio 兼容账号原样转发；Vertex 服务账号读取发布方列表后转换格式，上游中途或首页非 2xx 时原样返回该响应；
// Vertex API Key 账号返回内置列表。
func (s *GeminiMessagesCompatService) ForwardListModels(ctx context.Context, account *Account) (*UpstreamHTTPResult, error) {
	if account == nil {
		return nil, errors.New("account is nil")
	}
	if !account.IsVertexServiceAccount() {
		return s.ForwardAIStudioGET(ctx, account, "/v1beta/models")
	}
	if account.IsVertexAPIKey() {
		return geminiModelsJSONResult(http.StatusOK, gemini.FallbackModelsList())
	}

	modelIDs, failure, err := s.listVertexGeminiModels(ctx, account, account.VertexLocation(""))
	if err != nil {
		return nil, err
	}
	if failure != nil {
		return failure, nil
	}
	models := make([]gemini.Model, 0, len(modelIDs))
	for _, modelID := range modelIDs {
		models = append(models, gemini.FallbackModel(modelID))
	}
	return geminiModelsJSONResult(http.StatusOK, gemini.ModelsListResponse{Models: models})
}

// ForwardGetModel 返回 GET /v1beta/models/{model} 的 AI Studio 格式响应。
// Vertex 服务账号在该模型生成请求所用区域的列表中查找，找不到返回 404；
// Vertex API Key 账号按内置列表查找，未知名返回 404。
func (s *GeminiMessagesCompatService) ForwardGetModel(ctx context.Context, account *Account, model string) (*UpstreamHTTPResult, error) {
	if account == nil {
		return nil, errors.New("account is nil")
	}
	if !account.IsVertexServiceAccount() {
		return s.ForwardAIStudioGET(ctx, account, "/v1beta/models/"+model)
	}
	if account.IsVertexAPIKey() {
		if gemini.HasFallbackModel(model) {
			return geminiModelsJSONResult(http.StatusOK, gemini.FallbackModel(model))
		}
		return geminiModelNotFoundResult(model)
	}

	modelIDs, failure, err := s.listVertexGeminiModels(ctx, account, account.VertexLocation(model))
	if err != nil {
		return nil, err
	}
	if failure != nil {
		return failure, nil
	}
	if slices.Contains(modelIDs, model) {
		return geminiModelsJSONResult(http.StatusOK, gemini.FallbackModel(model))
	}
	return geminiModelNotFoundResult(model)
}
