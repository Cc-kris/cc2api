package service

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const (
	grokVideoContentMaxBytes = 128 << 20
	grokVideoContentTimeout  = 3 * time.Minute
)

var (
	errGrokVideoContentURL      = errors.New("grok media status returned an unsupported video content URL")
	errGrokVideoContentTooLarge = errors.New("grok video content exceeds the download limit")
)

// validateGrokVideoContentLocator returns only a vetted provider URL. Relay
// paths are markers, never destinations: the caller rebuilds the content URL
// from the same already-selected account. relayURL is that configured URL.
func validateGrokVideoContentLocator(body []byte, requestID, relayURL string) (signedURL string, relay bool, err error) {
	if !gjson.ValidBytes(body) {
		return "", false, errGrokVideoContentURL
	}
	for _, field := range []string{"request_id", "id"} {
		if id := gjson.GetBytes(body, field); id.Exists() && strings.TrimSpace(id.String()) != requestID {
			return "", false, errGrokVideoContentURL
		}
	}
	value := gjson.GetBytes(body, "video.url")
	if !value.Exists() || value.Type == gjson.Null || (value.Type == gjson.String && strings.TrimSpace(value.String()) == "") {
		return "", false, nil
	}
	if value.Type != gjson.String {
		return "", false, errGrokVideoContentURL
	}
	lookup, err := url.Parse(strings.TrimSpace(value.String()))
	if err != nil || lookup.User != nil || lookup.Opaque != "" || lookup.Fragment != "" || lookup.EscapedPath() == "" {
		return "", false, errGrokVideoContentURL
	}
	configured, _ := url.Parse(relayURL)
	// The relay's protected filename must point at this task, and absolutely
	// addressed relay markers must match the selected account's actual origin.
	canonical := "/videos/" + url.PathEscape(requestID) + "/content"
	path := lookup.EscapedPath()
	relayPath := path == canonical || path == "/v1"+canonical || (configured != nil && path == configured.EscapedPath())
	if relayPath && lookup.RawQuery == "" && !lookup.ForceQuery {
		if lookup.Scheme == "" && lookup.Host == "" && strings.HasPrefix(value.String(), "/") {
			return "", true, nil
		}
		if configured != nil && configured.Host != "" && sameGrokVideoOrigin(lookup, configured) {
			return "", true, nil
		}
	}
	segments := strings.Split(strings.Trim(path, "/"), "/")
	if n := len(segments); n >= 3 && segments[n-3] == "videos" && segments[n-1] == "content" {
		return "", false, errGrokVideoContentURL
	}
	if !strings.EqualFold(lookup.Scheme, "https") || !strings.EqualFold(lookup.Hostname(), "vidgen.x.ai") ||
		(lookup.Port() != "" && lookup.Port() != "443") || strings.HasSuffix(lookup.Host, ":") {
		return "", false, errGrokVideoContentURL
	}
	return lookup.String(), false, nil
}

func sameGrokVideoOrigin(a, b *url.URL) bool {
	effectivePort := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		switch strings.ToLower(u.Scheme) {
		case "https":
			return "443"
		case "http":
			return "80"
		}
		return ""
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && effectivePort(a) == effectivePort(b)
}

func grokVideoDownloadContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(WithHTTPUpstreamRedirectsDisabled(parent), grokVideoContentTimeout)
}

func copyGrokVideoContent(dst io.Writer, src io.Reader, limit int64) (int64, error) {
	written, err := io.Copy(dst, io.LimitReader(src, limit))
	if err != nil || written < limit {
		return written, err
	}
	var extra [1]byte
	if _, err = io.ReadFull(src, extra[:]); errors.Is(err, io.EOF) {
		return written, nil
	}
	if err != nil {
		return written, err
	}
	return written, errGrokVideoContentTooLarge
}
