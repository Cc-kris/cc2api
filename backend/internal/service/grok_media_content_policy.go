package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	grokVideoContentMaxBytes = 128 << 20
	grokVideoContentTimeout  = 3 * time.Minute
)

var (
	errGrokVideoContentURL      = errors.New("grok media status returned an unsupported video content URL")
	errGrokVideoContentTooLarge = errors.New("grok video content exceeds the download limit")
	errGrokVideoStagingBusy     = errors.New("grok video staging capacity exhausted")
	// Four slots at 128 MiB each cap unknown-length disk staging at 512 MiB
	// per process. Slots are held until the temporary file is removed.
	grokVideoStagingSlots = make(chan struct{}, 4)
)

type grokStatusValue struct{ start, end int }

// Decode the key spelling before checking duplicates. Retain the URL value's
// byte offsets so status rewriting does not reinterpret or reserialize other fields.
func grokStatusFields(data []byte, names ...string) (map[string]grokStatusValue, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return nil, errGrokVideoContentURL
	}
	fields := make(map[string]grokStatusValue, len(names))
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, errGrokVideoContentURL
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, errGrokVideoContentURL
		}
		for _, name := range names {
			if key != name {
				continue
			}
			if _, duplicate := fields[name]; duplicate {
				return nil, errGrokVideoContentURL
			}
			end := int(decoder.InputOffset())
			fields[name] = grokStatusValue{end - len(raw), end}
		}
	}
	if close, err := decoder.Token(); err != nil || close != json.Delim('}') {
		return nil, errGrokVideoContentURL
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errGrokVideoContentURL
	}
	return fields, nil
}

func grokStatusContentValue(data []byte, requestID string) (grokStatusValue, string, error) {
	fields, err := grokStatusFields(data, "id", "request_id", "status", "video")
	if err != nil {
		return grokStatusValue{}, "", err
	}
	for _, name := range []string{"id", "request_id", "status"} {
		if field, ok := fields[name]; ok {
			var value *string
			if err := json.Unmarshal(data[field.start:field.end], &value); err != nil || value == nil ||
				(name != "status" && strings.TrimSpace(*value) != requestID) {
				return grokStatusValue{}, "", errGrokVideoContentURL
			}
		}
	}
	video, ok := fields["video"]
	if !ok || bytes.Equal(data[video.start:video.end], []byte("null")) {
		return grokStatusValue{}, "", nil
	}
	videoFields, err := grokStatusFields(data[video.start:video.end], "url")
	if err != nil {
		return grokStatusValue{}, "", err
	}
	value, ok := videoFields["url"]
	if !ok {
		return grokStatusValue{}, "", nil
	}
	value.start += video.start
	value.end += video.start
	var locator string
	if err := json.Unmarshal(data[value.start:value.end], &locator); err != nil {
		return grokStatusValue{}, "", errGrokVideoContentURL
	}
	return value, strings.TrimSpace(locator), nil
}

// Relay values are markers, not destinations. The caller rebuilds the content
// URL from the same selected account after validating the marker's origin/path.
func validateGrokVideoContentLocator(body []byte, requestID, relayURL string) (signedURL string, relay bool, err error) {
	_, value, err := grokStatusContentValue(body, requestID)
	if err != nil || value == "" {
		return "", false, err
	}
	lookup, err := url.Parse(value)
	if err != nil || lookup.User != nil || lookup.Opaque != "" || lookup.Fragment != "" || lookup.EscapedPath() == "" {
		return "", false, errGrokVideoContentURL
	}
	configured, _ := url.Parse(relayURL)
	canonical := "/videos/" + url.PathEscape(requestID) + "/content"
	path := lookup.EscapedPath()
	relayPath := path == canonical || path == "/v1"+canonical || (configured != nil && path == configured.EscapedPath())
	if relayPath && lookup.RawQuery == "" && !lookup.ForceQuery {
		if lookup.Scheme == "" && lookup.Host == "" && strings.HasPrefix(value, "/") {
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

func rewriteGrokVideoLocator(body []byte, taskID, localURL string) ([]byte, error) {
	span, value, err := grokStatusContentValue(body, taskID)
	if err != nil || value == "" {
		return body, err
	}
	quoted, err := json.Marshal(localURL)
	if err != nil {
		return nil, err
	}
	out := append(make([]byte, 0, len(body)+len(quoted)), body[:span.start]...)
	out = append(out, quoted...)
	return append(out, body[span.end:]...), nil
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

// For an unknown length, stage up to the cap before committing any response.
// Otherwise a chunked client could mistake the capped prefix for a full video.
func stageGrokVideoContent(ctx context.Context, src io.Reader, limit int64) (*os.File, int64, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, nil, err
	}
	select {
	case grokVideoStagingSlots <- struct{}{}:
	default:
		return nil, 0, nil, errGrokVideoStagingBusy
	}
	file, err := os.CreateTemp("", "grok-video-*")
	if err != nil {
		<-grokVideoStagingSlots
		return nil, 0, nil, err
	}
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
		<-grokVideoStagingSlots
	}
	length, err := copyGrokVideoContent(file, src, limit)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		cleanup()
		return nil, 0, nil, err
	}
	return file, length, cleanup, nil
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
