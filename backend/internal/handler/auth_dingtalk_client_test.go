package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	dingTalkTestBaseURL = "https://dingtalk-fixture.invalid"
	dingTalkTestDeptURL = dingTalkTestBaseURL + "/stub"
)

type dingTalkTestTransport func(*http.Request) (*http.Response, error)

func (f dingTalkTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// Dispatch only the expected fixture request; never fall back to the network.
func newDingTalkTestHTTPClient(method, target string, handler http.HandlerFunc) *http.Client {
	return &http.Client{Transport: dingTalkTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.Body != nil {
			defer func() { _ = req.Body.Close() }()
		}
		if req.Method != method || req.URL.String() != target {
			return nil, errors.New("unexpected DingTalk fixture request method or URL")
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder.Result(), nil
	})}
}

func TestDingTalkClient_ExchangeCodeForUserToken_Success(t *testing.T) {
	const target = dingTalkTestBaseURL + "/v1.0/oauth2/userAccessToken"
	httpClient := newDingTalkTestHTTPClient(http.MethodPost, target, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accessToken":"USER_TOKEN_X","expireIn":7200,"refreshToken":"R","corpId":"dingABC"}`))
	})

	cli := &DingTalkClient{
		cfg: dingTalkClientConfig{
			ClientID: "k", ClientSecret: "s",
			TokenURL: target,
		},
		httpClient: httpClient,
	}
	resp, err := cli.ExchangeCodeForUserToken(context.Background(), "AUTH_CODE")
	require.NoError(t, err)
	require.Equal(t, "USER_TOKEN_X", resp.AccessToken)
	require.Equal(t, "dingABC", resp.CorpID)
}

func TestDingTalkClient_GetUnionIdByUserToken_Success(t *testing.T) {
	const target = dingTalkTestBaseURL + "/v1.0/contact/users/me"
	httpClient := newDingTalkTestHTTPClient(http.MethodGet, target, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "USER_TOKEN_X", r.Header.Get("x-acs-dingtalk-access-token"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"nick":"张三","unionId":"UID_AAA","openId":"OPEN","avatarUrl":"http://x"}`))
	})

	cli := &DingTalkClient{
		cfg:        dingTalkClientConfig{UserInfoURL: target},
		httpClient: httpClient,
	}
	unionID, nick, err := cli.GetUnionIdByUserToken(context.Background(), "USER_TOKEN_X")
	require.NoError(t, err)
	require.Equal(t, "UID_AAA", unionID)
	require.Equal(t, "张三", nick)
}

func TestDingTalkClient_GetAppToken_Cached(t *testing.T) {
	callCount := 0
	const target = dingTalkTestBaseURL + "/gettoken"
	httpClient := newDingTalkTestHTTPClient(http.MethodPost, target, func(w http.ResponseWriter, r *http.Request) {
		callCount++
		_, _ = w.Write([]byte(`{"accessToken":"APP_TKN","expireIn":7200}`))
	})

	cli := &DingTalkClient{
		cfg:        dingTalkClientConfig{ClientID: "k", ClientSecret: "s", TokenURL: target},
		httpClient: httpClient,
	}
	t1, err := cli.GetAppToken(context.Background())
	require.NoError(t, err)
	t2, err := cli.GetAppToken(context.Background())
	require.NoError(t, err)
	require.Equal(t, t1, t2)
	require.Equal(t, 1, callCount, "second call should hit cache")
}

func TestDingTalkClient_GetUserIdByUnionId_60011(t *testing.T) {
	const target = dingTalkTestBaseURL + "/v1.0/contact/users/byUnionId"
	httpClient := newDingTalkTestHTTPClient(http.MethodPost, target, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":60011,"errmsg":"not in directory"}`))
	})

	cli := &DingTalkClient{
		cfg:        dingTalkClientConfig{TokenURL: dingTalkTestBaseURL + "/gettoken"},
		httpClient: httpClient,
	}
	cli.appToken = "APP_TKN"
	cli.appTokenExp = time.Now().Add(time.Hour)
	cli.cfg.UserInfoURL = target

	_, err := cli.GetUserIdByUnionId(context.Background(), "UID_AAA")
	require.Error(t, err)
	apiErr, ok := err.(*DingTalkAPIError)
	require.True(t, ok)
	require.Equal(t, "60011", apiErr.Code)
}

// TestDingTalkClient_GetDeptInfo_Success 验证 GetDeptInfo 正常情况返回部门信息。
func TestDingTalkClient_GetDeptInfo_Success(t *testing.T) {
	const target = dingTalkTestDeptURL
	httpClient := newDingTalkTestHTTPClient(http.MethodPost, target, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok","result":{"dept_id":42,"name":"AI数据","parent_id":1}}`))
	})

	cli := &DingTalkClient{
		cfg: dingTalkClientConfig{
			UserInfoURL: target, // 不含 /contact/users/me，走 test stub 路径
		},
		httpClient: httpClient,
	}
	cli.appToken = "APP_TKN"
	cli.appTokenExp = time.Now().Add(time.Hour)

	info, err := cli.GetDeptInfo(context.Background(), 42)
	require.NoError(t, err)
	require.Equal(t, int64(42), info.DeptID)
	require.Equal(t, "AI数据", info.Name)
	require.Equal(t, int64(1), info.ParentID)
}

// TestDingTalkClient_GetDeptInfo_ErrCode60003 验证 errcode=60003（部门不存在）时返回错误。
func TestDingTalkClient_GetDeptInfo_ErrCode60003(t *testing.T) {
	const target = dingTalkTestDeptURL
	httpClient := newDingTalkTestHTTPClient(http.MethodPost, target, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":60003,"errmsg":"dept not found"}`))
	})

	cli := &DingTalkClient{
		cfg:        dingTalkClientConfig{UserInfoURL: target},
		httpClient: httpClient,
	}
	cli.appToken = "APP_TKN"
	cli.appTokenExp = time.Now().Add(time.Hour)

	_, err := cli.GetDeptInfo(context.Background(), 999)
	require.Error(t, err)
	apiErr, ok := err.(*DingTalkAPIError)
	require.True(t, ok)
	require.Equal(t, "60003", apiErr.Code)
}
