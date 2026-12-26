package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 所有请求都发往注入的假传输（httpUpstreamRecorder），测试凭据均为合成数据，不发生真实网络访问。

type geminiModelsTokenCacheStub struct {
	token string
}

func (c *geminiModelsTokenCacheStub) GetAccessToken(context.Context, string) (string, error) {
	if c.token == "" {
		return "", errors.New("missing token")
	}
	return c.token, nil
}

func (c *geminiModelsTokenCacheStub) SetAccessToken(context.Context, string, string, time.Duration) error {
	return nil
}

func (c *geminiModelsTokenCacheStub) DeleteAccessToken(context.Context, string) error {
	return nil
}

func (c *geminiModelsTokenCacheStub) AcquireRefreshLock(context.Context, string, time.Duration) (bool, error) {
	return false, nil
}

func (c *geminiModelsTokenCacheStub) ReleaseRefreshLock(context.Context, string) error {
	return nil
}

// geminiModelsVertexAccount 构造 Gemini 平台的 Vertex 服务账号（合成凭据）。
func geminiModelsVertexAccount(credentials map[string]any) *Account {
	merged := map[string]any{
		"service_account_json": map[string]any{
			"type":         "service_account",
			"project_id":   "synthetic-project",
			"private_key":  "-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----\n",
			"client_email": "svc@synthetic-project.iam.example",
		},
	}
	for key, value := range credentials {
		merged[key] = value
	}
	return &Account{
		ID:          901,
		Platform:    PlatformGemini,
		Type:        AccountTypeServiceAccount,
		Credentials: merged,
	}
}

func geminiModelsTokenProvider() *GeminiTokenProvider {
	return NewGeminiTokenProvider(nil, &geminiModelsTokenCacheStub{token: "ya29.synthetic"}, nil)
}

func geminiModelsSyncService(up *httpUpstreamRecorder) *AccountTestService {
	return &AccountTestService{
		httpUpstream:        up,
		cfg:                 upstreamModelSyncTestConfig(),
		geminiTokenProvider: geminiModelsTokenProvider(),
	}
}

func geminiModelsJSON(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// geminiModelsPageBody 生成一页发布方模型列表，names 为模型 ID（不含前缀），next 为空表示最后一页。
func geminiModelsPageBody(names []string, next string) string {
	entries := make([]string, 0, len(names))
	for _, name := range names {
		entries = append(entries, fmt.Sprintf(`{"name":"publishers/google/models/%s"}`, name))
	}
	body := `{"publisherModels":[` + strings.Join(entries, ",") + `]`
	if next != "" {
		body += fmt.Sprintf(`,"nextPageToken":%q`, next)
	}
	return body + "}"
}

func TestGeminiModelsBuildPublisherURL(t *testing.T) {
	t.Parallel()

	u, err := buildVertexPublisherModelsURL("global", "")
	require.NoError(t, err)
	require.Equal(t, "https://aiplatform.googleapis.com/v1beta1/publishers/google/models?pageSize=300", u)

	u, err = buildVertexPublisherModelsURL("us-central1", "next/page+token")
	require.NoError(t, err)
	require.Equal(t, "https://us-central1-aiplatform.googleapis.com/v1beta1/publishers/google/models?pageSize=300&pageToken=next%2Fpage%2Btoken", u)

	_, err = buildVertexPublisherModelsURL("US/BAD", "")
	require.Error(t, err)
}

func TestGeminiModelsSyncVertexPaginatesAndFilters(t *testing.T) {
	t.Parallel()

	up := &httpUpstreamRecorder{responses: []*http.Response{
		geminiModelsJSON(http.StatusOK, geminiModelsPageBody([]string{"gemini-2.5-pro", "gemma-3", "gemini-2.5-flash", "gemini-"}, "tok1")),
		geminiModelsJSON(http.StatusOK, geminiModelsPageBody([]string{"gemini-2.5-pro", "veo-3"}, "")),
	}}
	models, err := geminiModelsSyncService(up).fetchVertexGeminiUpstreamModels(context.Background(), geminiModelsVertexAccount(nil))
	require.NoError(t, err)
	require.Equal(t, []string{"gemini-2.5-flash", "gemini-2.5-pro"}, models)

	require.Len(t, up.requests, 2)
	require.Equal(t, "https://us-central1-aiplatform.googleapis.com/v1beta1/publishers/google/models?pageSize=300", up.requests[0].URL.String())
	require.Equal(t, "https://us-central1-aiplatform.googleapis.com/v1beta1/publishers/google/models?pageSize=300&pageToken=tok1", up.requests[1].URL.String())
	require.Equal(t, "Bearer ya29.synthetic", up.requests[0].Header.Get("Authorization"))
}

func TestGeminiModelsSyncRejectsRepeatedPageToken(t *testing.T) {
	t.Parallel()

	up := &httpUpstreamRecorder{responses: []*http.Response{
		geminiModelsJSON(http.StatusOK, geminiModelsPageBody([]string{"gemini-2.5-pro"}, "same")),
		geminiModelsJSON(http.StatusOK, geminiModelsPageBody([]string{"gemini-2.5-flash"}, "same")),
		geminiModelsJSON(http.StatusOK, geminiModelsPageBody([]string{"gemini-3-pro"}, "")),
	}}
	_, err := geminiModelsSyncService(up).fetchVertexGeminiUpstreamModels(context.Background(), geminiModelsVertexAccount(nil))
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	require.Equal(t, UpstreamModelSyncErrorUpstream, syncErr.Kind)
	require.Len(t, up.requests, 2, "a repeated token must stop pagination without another request")
}

func TestGeminiModelsSyncFirstPageNotFoundKeepsStatus(t *testing.T) {
	t.Parallel()

	up := &httpUpstreamRecorder{responses: []*http.Response{
		geminiModelsJSON(http.StatusNotFound, `{"error":{"code":404}}`),
	}}
	_, err := geminiModelsSyncService(up).fetchVertexGeminiUpstreamModels(context.Background(), geminiModelsVertexAccount(nil))
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	require.Equal(t, http.StatusNotFound, syncErr.StatusCode)
}

func TestGeminiModelsSyncMidPageErrorKeepsStatus(t *testing.T) {
	t.Parallel()

	up := &httpUpstreamRecorder{responses: []*http.Response{
		geminiModelsJSON(http.StatusOK, geminiModelsPageBody([]string{"gemini-2.5-pro"}, "tok1")),
		geminiModelsJSON(http.StatusInternalServerError, `{"error":{"code":500}}`),
	}}
	_, err := geminiModelsSyncService(up).fetchVertexGeminiUpstreamModels(context.Background(), geminiModelsVertexAccount(nil))
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	require.Equal(t, http.StatusInternalServerError, syncErr.StatusCode, "a mid-pagination failure keeps the upstream status")
	require.Len(t, up.requests, 2)
}

func TestGeminiModelsSyncRejectsEmptyDirectory(t *testing.T) {
	t.Parallel()

	up := &httpUpstreamRecorder{responses: []*http.Response{
		geminiModelsJSON(http.StatusOK, geminiModelsPageBody([]string{"gemma-3", "veo-3"}, "")),
	}}
	_, err := geminiModelsSyncService(up).fetchVertexGeminiUpstreamModels(context.Background(), geminiModelsVertexAccount(nil))
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	require.Equal(t, UpstreamModelSyncErrorUpstream, syncErr.Kind)
}

func TestGeminiModelsSyncRejectsPageLoopAtLimit(t *testing.T) {
	t.Parallel()

	responses := make([]*http.Response, 0, vertexPublisherModelsMaxPages+1)
	for i := 0; i < vertexPublisherModelsMaxPages+1; i++ {
		responses = append(responses, geminiModelsJSON(http.StatusOK,
			geminiModelsPageBody([]string{"gemini-2.5-pro"}, fmt.Sprintf("tok%d", i))))
	}
	up := &httpUpstreamRecorder{responses: responses}
	_, err := geminiModelsSyncService(up).fetchVertexGeminiUpstreamModels(context.Background(), geminiModelsVertexAccount(nil))
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	require.Len(t, up.requests, vertexPublisherModelsMaxPages, "pagination must stop at the page limit")
}

func TestGeminiModelsSyncRejectsInvalidLocationWithoutRequest(t *testing.T) {
	t.Parallel()

	up := &httpUpstreamRecorder{}
	_, err := geminiModelsSyncService(up).fetchVertexGeminiUpstreamModels(context.Background(),
		geminiModelsVertexAccount(map[string]any{"location": "US/BAD"}))
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	require.Equal(t, UpstreamModelSyncErrorConfiguration, syncErr.Kind)
	require.Empty(t, up.requests)
}

func TestGeminiModelsSyncRejectsInvalidCredentialsWithoutRequest(t *testing.T) {
	t.Parallel()

	up := &httpUpstreamRecorder{}
	_, err := geminiModelsSyncService(up).fetchVertexGeminiUpstreamModels(context.Background(),
		geminiModelsVertexAccount(map[string]any{"service_account_json": "not json"}))
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	require.Equal(t, UpstreamModelSyncErrorConfiguration, syncErr.Kind)
	require.Empty(t, up.requests)
}

func TestGeminiModelsSyncVertexAPIKeyUnsupported(t *testing.T) {
	t.Parallel()

	up := &httpUpstreamRecorder{}
	_, err := geminiModelsSyncService(up).fetchVertexGeminiUpstreamModels(context.Background(),
		geminiModelsVertexAccount(map[string]any{"auth_mode": "apikey"}))
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	require.Equal(t, UpstreamModelSyncErrorUnsupported, syncErr.Kind)
	require.Empty(t, up.requests)
}

func geminiModelsGatewayService(up *httpUpstreamRecorder) *GeminiMessagesCompatService {
	return &GeminiMessagesCompatService{
		httpUpstream:  up,
		cfg:           upstreamModelSyncTestConfig(),
		tokenProvider: geminiModelsTokenProvider(),
	}
}

func TestGeminiModelsForwardListConvertsVertexEnvelope(t *testing.T) {
	t.Parallel()

	up := &httpUpstreamRecorder{responses: []*http.Response{
		geminiModelsJSON(http.StatusOK, geminiModelsPageBody([]string{"gemini-2.5-pro", "gemma-3"}, "")),
	}}
	res, err := geminiModelsGatewayService(up).ForwardListModels(context.Background(), geminiModelsVertexAccount(nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode)

	var payload struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal(res.Body, &payload))
	require.Len(t, payload.Models, 1)
	require.Contains(t, payload.Models[0].Name, "gemini-2.5-pro")
}

func TestGeminiModelsForwardListMidPageErrorKeepsStatus(t *testing.T) {
	t.Parallel()

	up := &httpUpstreamRecorder{responses: []*http.Response{
		geminiModelsJSON(http.StatusOK, geminiModelsPageBody([]string{"gemini-2.5-pro"}, "tok1")),
		geminiModelsJSON(http.StatusTooManyRequests, `{"error":{"code":429}}`),
	}}
	res, err := geminiModelsGatewayService(up).ForwardListModels(context.Background(), geminiModelsVertexAccount(nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusTooManyRequests, res.StatusCode, "the failing page is returned as-is")
	require.Contains(t, string(res.Body), `"code":429`)
}

func TestGeminiModelsForwardGetFindsAndReturnsNotFound(t *testing.T) {
	t.Parallel()

	svc := geminiModelsGatewayService(&httpUpstreamRecorder{responses: []*http.Response{
		geminiModelsJSON(http.StatusOK, geminiModelsPageBody([]string{"gemini-2.5-pro"}, "")),
	}})
	res, err := svc.ForwardGetModel(context.Background(), geminiModelsVertexAccount(nil), "gemini-2.5-pro")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode)

	svc = geminiModelsGatewayService(&httpUpstreamRecorder{responses: []*http.Response{
		geminiModelsJSON(http.StatusOK, geminiModelsPageBody([]string{"gemini-2.5-pro"}, "")),
	}})
	res, err = svc.ForwardGetModel(context.Background(), geminiModelsVertexAccount(nil), "gemini-unknown")
	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, res.StatusCode)
	require.Contains(t, string(res.Body), "models/gemini-unknown is not found")
}

func TestGeminiModelsForwardGetVertexAPIKeyUnknownNotFound(t *testing.T) {
	t.Parallel()

	up := &httpUpstreamRecorder{}
	res, err := geminiModelsGatewayService(up).ForwardGetModel(context.Background(),
		geminiModelsVertexAccount(map[string]any{"auth_mode": "apikey"}), "gemini-no-such-model")
	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, res.StatusCode)
	require.Empty(t, up.requests, "API key accounts answer from the built-in list without upstream calls")
}
