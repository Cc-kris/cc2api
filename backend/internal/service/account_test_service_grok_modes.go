package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	_ "golang.org/x/image/webp"
)

// AccountTestOptions contains optional Grok test inputs. Voice and arbitrary
// output sinks are not supported by the V06 admin test.
type AccountTestOptions struct {
	ImageDataURL   string `json:"image_data_url"`
	AudioDataURL   string `json:"audio_data_url"`
	VideoUploadURL string `json:"video_upload_url"`
}

const (
	grokTestImageLimit = 4 << 20
	grokTestVideoLimit = 16 << 20
	grokTestJSONLimit  = 256 << 10
	grokTestTextLimit  = 64 << 10
	grokTestPollLimit  = 30
)

// Preview events contain inline media. Bound concurrent buffering and JSON
// encoding, not just the bytes read from any one upstream response.
var grokTestMediaSlots = make(chan struct{}, 2)

func (s *AccountTestService) testGrokAccountMode(c *gin.Context, account *Account, model, prompt, mode string, opts AccountTestOptions) error {
	if !c.Writer.Written() {
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-store")
		c.Header("X-Accel-Buffering", "no")
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	legacy := mode == "" || mode == AccountTestModeDefault
	if legacy {
		mode = "text"
	}
	switch mode {
	case "text", "image", "video", "search":
	default:
		return s.sendErrorAndEnd(c, "Unsupported Grok test mode")
	}
	if strings.TrimSpace(opts.AudioDataURL) != "" {
		return s.sendErrorAndEnd(c, "Grok voice tests are not supported")
	}
	if strings.TrimSpace(opts.VideoUploadURL) != "" {
		return s.sendErrorAndEnd(c, "Custom video upload URLs are not supported in account tests")
	}
	model, prompt = strings.TrimSpace(model), strings.TrimSpace(prompt)
	if len(model) > 256 || len(prompt) > 8<<10 {
		return s.sendErrorAndEnd(c, "Grok test model or prompt is too long")
	}
	if mode == "image" || mode == "video" {
		select {
		case grokTestMediaSlots <- struct{}{}:
			defer func() { <-grokTestMediaSlots }()
		default:
			return s.sendErrorAndEnd(c, "Grok media tests are busy; try again later")
		}
	}
	var source string
	if raw := strings.TrimSpace(opts.ImageDataURL); raw != "" {
		if mode != "image" && mode != "video" {
			return s.sendErrorAndEnd(c, "A source image is only supported in image and video tests")
		}
		var err error
		source, err = normalizeGrokTestImageDataURL(raw)
		if err != nil {
			return s.sendErrorAndEnd(c, err.Error())
		}
	}
	if s.httpUpstream == nil {
		return s.sendErrorAndEnd(c, "HTTP upstream not configured")
	}
	ctx, cancel := context.WithTimeout(WithHTTPUpstreamRedirectsDisabled(c.Request.Context()), 65*time.Second)
	defer cancel()
	token, err := s.grokTestCredential(ctx, account)
	if err != nil {
		return s.sendErrorAndEnd(c, err.Error())
	}
	switch mode {
	case "text", "search":
		err = s.runGrokTestResponses(c, ctx, account, token, model, prompt, mode == "search")
	case "image":
		err = s.runGrokTestImage(c, ctx, account, token, model, prompt, source)
	case "video":
		err = s.runGrokTestVideo(c, ctx, account, token, model, prompt, source, 2*time.Second)
	}
	if ctx.Err() != nil {
		if c.Request.Context().Err() != nil {
			return c.Request.Context().Err()
		}
		return s.sendErrorAndEnd(c, "Grok account test timed out")
	}
	if err != nil {
		return s.sendErrorAndEnd(c, err.Error())
	}
	s.sendEvent(c, TestEvent{Type: "test_complete", Success: true})
	return nil
}

func (s *AccountTestService) grokTestCredential(ctx context.Context, account *Account) (string, error) {
	switch account.Type {
	case AccountTypeOAuth:
		if s.grokTokenProvider == nil {
			return "", errors.New("Grok token provider not configured")
		}
		token, err := s.grokTokenProvider.GetAccessTokenForManualTest(ctx, account)
		if err != nil {
			return "", errors.New(grokManualCredentialMessage(err))
		}
		return token, nil
	case AccountTypeAPIKey:
		if token := strings.TrimSpace(account.GetCredential("api_key")); token != "" {
			return token, nil
		}
		return "", errors.New("Grok API key is missing")
	default:
		return "", errors.New("Unsupported Grok account type")
	}
}

func (s *AccountTestService) doGrokTestRequest(ctx context.Context, account *Account, token, method, target, accept string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), method, target, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("Failed to create Grok test request")
	}
	req.Header.Set("Accept", accept)
	if len(body) != 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	proxy := ""
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
		if account.IsGrokOAuth() && isGrokCLIProxyTarget(target) {
			applyGrokCLIHeaders(req.Header)
		}
		account.ApplyHeaderOverrides(req.Header)
		if account.ProxyID != nil && account.Proxy != nil {
			proxy = account.Proxy.URL()
		}
	}
	resp, err := s.httpUpstream.Do(req, proxy, account.ID, account.Concurrency)
	if err != nil || resp == nil || resp.Body == nil {
		return nil, errors.New("Grok test request failed")
	}
	return resp, nil
}

// grokTestResponseError inspects a bounded prefix and restores the body for the
// response owner. Only fixed diagnostic labels reach the account test stream.
func grokTestResponseError(resp *http.Response, operation string) error {
	original := resp.Body
	prefix, err := io.ReadAll(io.LimitReader(original, grokTestTextLimit+1))
	var remainder io.Reader = original
	if err != nil {
		remainder = prefixTerminalErrorReader{err: err}
	} else if len(prefix) <= grokTestTextLimit {
		remainder = http.NoBody
	}
	resp.Body = &replayStreamBody{
		Reader: io.MultiReader(bytes.NewReader(prefix), remainder),
		Closer: original,
	}

	message := fmt.Sprintf("%s returned %d", operation, resp.StatusCode)
	if err != nil || len(prefix) > grokTestTextLimit {
		return errors.New(message)
	}
	_, freeExhausted := grokFreeQuotaError(resp.StatusCode, prefix)
	switch {
	case isGrokContentPolicyRejection(resp.StatusCode, prefix):
		message += " (content policy rejected)"
	case freeExhausted:
		message += " (free usage exhausted)"
	case (resp.StatusCode == http.StatusPaymentRequired || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) && isGrokSpendingLimitError(prefix):
		message += " (billing limit reached)"
	}
	return errors.New(message)
}

func (s *AccountTestService) runGrokTestResponses(c *gin.Context, ctx context.Context, account *Account, token, model, prompt string, search bool) error {
	target, err := buildGrokResponsesURL(account, s.cfg, s.settingService)
	if err != nil {
		return errors.New("Invalid Grok base URL")
	}
	if search {
		model = grokDefaultResponsesModel
	}
	if model == "" {
		model = grokDefaultResponsesModel
	}
	if mapped := strings.TrimSpace(account.GetMappedModel(model)); mapped != "" {
		model = mapped
	}
	if prompt == "" {
		prompt = grokQuotaProbeInput
		if search {
			prompt = "Find the official xAI developer documentation for web search. Summarize it in one sentence."
		}
	}
	accept := "application/json, text/event-stream"
	payload := map[string]any{"model": model, "input": prompt, "stream": !search}
	if search {
		payload["tools"] = []map[string]string{{"type": "web_search"}}
		payload["include"] = []string{"web_search_call.action.sources"}
		payload["store"] = false
		accept = "application/json"
	}
	body, _ := json.Marshal(payload)
	s.sendEvent(c, TestEvent{Type: "test_start", Model: model})
	resp, err := s.doGrokTestRequest(ctx, account, token, http.MethodPost, target, accept, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return grokTestResponseError(resp, "Grok Responses API")
	}
	if !search {
		return s.streamGrokTestText(c, resp.Body, token)
	}
	data, err := readGrokTestResponse(resp, grokTestJSONLimit)
	if err != nil {
		return err
	}
	response := gjson.ParseBytes(data)
	status := response.Get("status").String()
	upstreamError := response.Get("error")
	output := response.Get("output").Array()
	foundSearch := false
	for _, item := range output {
		if item.Get("type").String() == "web_search_call" && item.Get("status").String() == "completed" {
			foundSearch = true
			break
		}
	}
	if !gjson.ValidBytes(data) || (status != "" && status != "completed") || upstreamError.Type != gjson.Null || !foundSearch {
		return errors.New("Grok test returned no web search result")
	}
	for _, item := range output {
		if item.Get("type").String() != "message" {
			continue
		}
		for _, part := range item.Get("content").Array() {
			if text := part.Get("text").String(); text != "" {
				s.sendEvent(c, TestEvent{Type: "content", Text: strings.ReplaceAll(text, token, "[redacted]")})
				return nil
			}
		}
	}
	s.sendEvent(c, TestEvent{Type: "content", Text: "Grok web search completed"})
	return nil
}

// errGrokTestStreamTooLarge is returned by grokTestStreamLimitReader when the
// upstream stream still has data after the total byte cap is consumed.
var errGrokTestStreamTooLarge = errors.New("Grok test stream exceeds total size limit")

// grokTestStreamLimitReader caps the whole stream like io.LimitReader, but
// reports an error instead of EOF when bytes remain past the cap. Tracks whether
// the size limit was hit for truncation detection.
type grokTestStreamLimitReader struct {
	r         io.Reader
	remaining int64
	limitHit  bool // Set to true when remaining <= 0 is first encountered
}

func (l *grokTestStreamLimitReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if l.remaining <= 0 {
		l.limitHit = true // Mark that we reached the size cap
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			return 0, errGrokTestStreamTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.r.Read(p)
	l.remaining -= int64(n)
	return n, err
}

func (s *AccountTestService) streamGrokTestText(c *gin.Context, body io.Reader, token string) error {
	limiter := &grokTestStreamLimitReader{r: body, remaining: grokTestJSONLimit}
	scan := bufio.NewScanner(limiter)
	scan.Buffer(make([]byte, 4096), grokTestTextLimit)
	var text strings.Builder
	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if !gjson.Valid(raw) {
			continue
		}
		event := gjson.Parse(raw)
		switch event.Get("type").String() {
		case "response.output_text.delta":
			delta := event.Get("delta").String()
			if len(delta)+text.Len() > grokTestTextLimit {
				return errors.New("Grok text preview is too large")
			}
			text.WriteString(delta)
		case "response.completed", "response.done":
			if text.Len() > 0 {
				s.sendEvent(c, TestEvent{Type: "content", Text: strings.ReplaceAll(text.String(), token, "[redacted]")})
			}
			return nil
		case "response.failed", "response.incomplete", "error":
			return errors.New("Grok test response failed")
		}
	}
	// Check for scanner errors (e.g., line too long, reader error) before
	// assuming the stream ended cleanly. This distinguishes a malformed or
	// oversized response from an incomplete one.
	if err := scan.Err(); err != nil {
		if errors.Is(err, errGrokTestStreamTooLarge) {
			return errors.New("Grok test stream is too large")
		}
		return errors.New("Grok test stream read error")
	}
	// If the size limit was hit without a complete response, the stream was
	// truncated. This is a bounded read-limit error, not an incomplete protocol.
	if limiter.limitHit {
		return errors.New("Grok test stream exceeds total size limit")
	}
	return errors.New("Grok stream ended before response.completed")
}

func (s *AccountTestService) runGrokTestImage(c *gin.Context, ctx context.Context, account *Account, token, model, prompt, source string) error {
	endpoint := GrokMediaEndpointImagesGenerations
	if source != "" {
		endpoint = GrokMediaEndpointImagesEdits
	}
	if model == "" {
		model = "grok-imagine"
	}
	model = account.GetMappedModel(NormalizeGrokMediaModelForEndpoint(endpoint, model, source != ""))
	if prompt == "" {
		prompt = "Draw a small orange cat on a plain background."
	}
	payload := map[string]any{"model": model, "prompt": prompt, "n": 1, "response_format": "b64_json"}
	if source != "" {
		payload["image"] = map[string]string{"type": "image_url", "url": source}
	}
	target, err := buildGrokMediaURL(account, s.cfg, endpoint, "")
	if err != nil {
		return errors.New("Invalid Grok media base URL")
	}
	body, _ := json.Marshal(payload)
	s.sendEvent(c, TestEvent{Type: "test_start", Model: model})
	resp, err := s.doGrokTestRequest(ctx, account, token, http.MethodPost, target, "application/json", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return grokTestResponseError(resp, "Grok image test")
	}
	data, err := readGrokTestResponse(resp, int64(base64.StdEncoding.EncodedLen(grokTestImageLimit)+65536))
	if err != nil {
		return err
	}
	var result struct {
		Data []struct {
			Base64 string `json:"b64_json"`
		} `json:"data"`
	}
	if json.Unmarshal(data, &result) != nil || len(result.Data) != 1 || result.Data[0].Base64 == "" {
		return errors.New("Grok test returned no inline image preview")
	}
	imageBytes, err := decodeGrokTestBase64(result.Data[0].Base64)
	if err != nil {
		return errors.New("Invalid Grok image preview")
	}
	mime, err := grokTestRasterMIME(imageBytes, 1)
	if err != nil {
		return errors.New("Invalid Grok image preview")
	}
	s.sendEvent(c, TestEvent{Type: "image", ImageURL: grokTestDataURL(mime, imageBytes), MimeType: mime})
	return nil
}

func (s *AccountTestService) runGrokTestVideo(c *gin.Context, ctx context.Context, account *Account, token, model, prompt, source string, interval time.Duration) error {
	const endpoint = GrokMediaEndpointVideosGenerations
	if model == "" {
		model = "grok-imagine-video"
	}
	model = account.GetMappedModel(NormalizeGrokMediaModelForEndpoint(endpoint, model, source != ""))
	if prompt == "" {
		prompt = "A green leaf moves gently in the breeze."
	}
	payload := map[string]any{"model": model, "prompt": prompt, "duration": 6, "resolution": "480p", "aspect_ratio": "16:9"}
	if source != "" {
		payload["image"] = map[string]string{"type": "image_url", "url": source}
	}
	target, err := buildGrokMediaURL(account, s.cfg, endpoint, "")
	if err != nil {
		return errors.New("Invalid Grok media base URL")
	}
	body, _ := json.Marshal(payload)
	s.sendEvent(c, TestEvent{Type: "test_start", Model: model})
	created, err := s.grokTestVideoJSON(ctx, account, token, http.MethodPost, target, body)
	if err != nil {
		return err
	}
	requestID := extractGrokMediaVideoRequestID(created)
	if !validGrokTestTaskID(requestID) {
		return errors.New("Grok video test returned an invalid task ID")
	}
	// Validate duplicate or conflicting IDs before using the task in any URL.
	if _, _, err := grokStatusContentValue(created, requestID); err != nil {
		return errors.New("Grok video test returned an invalid task ID")
	}
	statusURL, err := buildGrokMediaURL(account, s.cfg, GrokMediaEndpointVideoStatus, requestID)
	if err != nil {
		return errors.New("Invalid Grok video test status URL")
	}
	s.sendEvent(c, TestEvent{Type: "status", Status: "pending", Text: "Waiting for Grok video generation"})
	for i := 0; i < grokTestPollLimit; i++ {
		if i > 0 {
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		status, err := s.grokTestVideoJSON(ctx, account, token, http.MethodGet, statusURL, nil)
		if err != nil {
			return err
		}
		signed, relay, err := validateGrokVideoContentLocator(status, requestID, statusURL+"/content")
		if err != nil {
			return errors.New("Grok video test returned an unsupported preview")
		}
		switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(status, "status").String())) {
		case "done", "completed", "succeeded":
			if !relay && signed == "" {
				return errors.New("Grok video test did not return a preview")
			}
			if relay {
				return s.emitGrokTestVideo(c, ctx, account, token, statusURL+"/content")
			}
			return s.emitGrokTestVideo(c, ctx, account, "", signed)
		case "pending", "processing", "running", "queued", "in_progress":
			continue
		case "failed", "expired", "cancelled", "canceled":
			return errors.New("Grok video generation failed")
		default:
			return errors.New("Grok video test returned an unknown status")
		}
	}
	return errors.New("Grok video test exceeded its poll limit")
}

func validGrokTestTaskID(id string) bool {
	if len(id) == 0 || len(id) > 128 || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}

func (s *AccountTestService) grokTestVideoJSON(ctx context.Context, account *Account, token, method, target string, body []byte) ([]byte, error) {
	resp, err := s.doGrokTestRequest(ctx, account, token, method, target, "application/json", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return nil, grokTestResponseError(resp, "Grok video test")
	}
	return readGrokTestResponse(resp, grokTestJSONLimit)
}

func (s *AccountTestService) emitGrokTestVideo(c *gin.Context, ctx context.Context, account *Account, token, target string) error {
	resp, err := s.doGrokTestRequest(ctx, account, token, http.MethodGet, target, "video/mp4", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return grokTestResponseError(resp, "Grok video preview download")
	}
	data, err := readGrokTestResponse(resp, grokTestVideoLimit)
	if err != nil {
		return err
	}
	const mime = "video/mp4"
	if http.DetectContentType(data) != mime {
		return errors.New("Grok video preview was not an MP4")
	}
	s.sendEvent(c, TestEvent{Type: "video", VideoURL: grokTestDataURL(mime, data), MimeType: mime})
	return nil
}

func readGrokTestResponse(resp *http.Response, limit int64) ([]byte, error) {
	if resp.ContentLength > limit {
		return nil, errors.New("Grok test response is too large")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || (resp.ContentLength > 0 && int64(len(data)) < resp.ContentLength) {
		return nil, errors.New("Failed to read Grok test response")
	}
	if int64(len(data)) > limit {
		return nil, errors.New("Grok test response is too large")
	}
	return data, nil
}

func decodeGrokTestBase64(encoded string) ([]byte, error) {
	if len(encoded) > base64.StdEncoding.EncodedLen(grokTestImageLimit) || strings.ContainsAny(encoded, "\r\n") {
		return nil, errors.New("Invalid Grok test image data")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(data) > grokTestImageLimit {
		return nil, errors.New("Invalid Grok test image data")
	}
	return data, nil
}

func normalizeGrokTestImageDataURL(raw string) (string, error) {
	header, encoded, ok := strings.Cut(raw, ",")
	if !ok || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") {
		return "", errors.New("Source image must be a base64 raster data URL")
	}
	data, err := decodeGrokTestBase64(encoded)
	if err != nil {
		return "", err
	}
	mime, err := grokTestRasterMIME(data, 8)
	if err != nil || header != "data:"+mime+";base64" {
		return "", errors.New("Source image must be PNG, JPEG, GIF or WebP with valid dimensions and matching MIME type")
	}
	return grokTestDataURL(mime, data), nil
}

func grokTestRasterMIME(data []byte, minDimension int) (string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < minDimension || cfg.Height < minDimension || cfg.Width > 8192 || cfg.Height > 8192 || cfg.Width*cfg.Height > 16<<20 {
		return "", errors.New("Invalid image dimensions")
	}
	switch format {
	case "png", "jpeg", "gif", "webp":
		return "image/" + format, nil
	default:
		return "", errors.New("Unsupported image type")
	}
}

func grokTestDataURL(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}
