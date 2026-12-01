//go:build unit

package xai

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// V06-AC39: the device-flow browser is only allowed to talk to the two real
// xAI authentication hosts over HTTPS on 443. A cookie setter that points at
// another origin (or a downgraded one) is refused before any request is made.
func TestAC39SafeXAIAuthURLOnlyAcceptsOfficialHTTPS(t *testing.T) {
	trusted := []string{
		"https://accounts.x.ai/",
		"https://accounts.x.ai:443/account",
		"https://auth.x.ai/oauth2/device/verify?user_code=ABCD",
	}
	for _, raw := range trusted {
		require.True(t, safeXAIAuthURL(raw), "expected %q to be trusted", raw)
	}

	untrusted := []string{
		"",
		"http://accounts.x.ai/",
		"http://auth.x.ai/oauth2/device/verify",
		"https://accounts.x.ai:8443/",
		"https://evil.test/",
		"https://accounts.x.ai.evil.test/",
		"https://user:pass@accounts.x.ai/",
		"//accounts.x.ai/",
		"accounts.x.ai",
	}
	for _, raw := range untrusted {
		require.False(t, safeXAIAuthURL(raw), "expected %q to be refused", raw)
	}
}

// V06-AC39: Set-Cookie from an allowlisted host still has to pass the jar
// filter — oversized values/names are dropped, and a cookie can never be
// widened past the host that set it.
func TestAC39CaptureCookiesDropsOversizedAndWidenedCookies(t *testing.T) {
	newFlow := func(t *testing.T) (*ssoDeviceFlow, *url.URL) {
		t.Helper()
		jar, err := cookiejar.New(nil)
		require.NoError(t, err)
		accountsURL, err := url.Parse("https://accounts.x.ai/")
		require.NoError(t, err)
		return &ssoDeviceFlow{cookieJar: jar}, accountsURL
	}

	t.Run("oversized value and name are dropped", func(t *testing.T) {
		flow, accountsURL := newFlow(t)
		oversized := strings.Repeat("v", ssoMaxTokenLength+1)
		boundary := strings.Repeat("v", ssoMaxTokenLength)
		longName := strings.Repeat("n", 129)

		flow.captureCookies(accountsURL, ssoDeviceResponse(http.StatusOK, http.Header{"Set-Cookie": {
			"kept=ok; Path=/",
			"boundary=" + boundary + "; Path=/",
			"oversized=" + oversized + "; Path=/",
			longName + "=x; Path=/",
		}}, ""))

		header := flow.cookieHeader(accountsURL)
		require.Contains(t, header, "kept=ok")
		require.Contains(t, header, "boundary="+boundary)
		require.NotContains(t, header, "oversized=")
		require.NotContains(t, header, longName+"=")
	})

	t.Run("domain cannot be widened to a sibling host", func(t *testing.T) {
		flow, accountsURL := newFlow(t)
		flow.captureCookies(accountsURL, ssoDeviceResponse(http.StatusOK, http.Header{"Set-Cookie": {
			"host-only=accounts; Path=/",
			"parent-domain=dropped; Domain=x.ai; Path=/",
			"other-host=dropped; Domain=auth.x.ai; Path=/",
		}}, ""))

		require.Equal(t, "host-only=accounts", flow.cookieHeader(accountsURL))

		authURL, err := url.Parse("https://auth.x.ai/")
		require.NoError(t, err)
		require.Empty(t, flow.cookieHeader(authURL))
	})

	t.Run("only accounts.x.ai may set an sso credential", func(t *testing.T) {
		flow, accountsURL := newFlow(t)
		flow.captureCookies(accountsURL, ssoDeviceResponse(http.StatusOK, http.Header{"Set-Cookie": {
			"sso=accounts-sso; Path=/",
			"sso-rw=accounts-sso-rw; Path=/",
		}}, ""))
		header := flow.cookieHeader(accountsURL)
		require.Contains(t, header, "sso=accounts-sso")
		require.Contains(t, header, "sso-rw=accounts-sso-rw")

		authFlow, _ := newFlow(t)
		authURL, err := url.Parse("https://auth.x.ai/")
		require.NoError(t, err)
		authFlow.captureCookies(authURL, ssoDeviceResponse(http.StatusOK, http.Header{"Set-Cookie": {
			"csrf=ok; Path=/",
			"sso=injected; Path=/",
			"sso-rw=injected; Path=/",
		}}, ""))
		header = authFlow.cookieHeader(authURL)
		require.Contains(t, header, "csrf=ok")
		require.NotContains(t, header, "sso=")
		require.NotContains(t, header, "sso-rw=")
	})
}
