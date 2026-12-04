package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

const defaultImageMaxDownloadBytes int64 = 32 << 20 // 32 MiB

// ImageStorage 把图片字节写入对象存储并返回可访问 URL。
//
// 这是对象存储的可插拔抽象：适配一个新的对象存储厂商，只需实现本接口
// （例如包一个厂商 SDK），无需改动任务/网关逻辑。仓库内自带一个 S3 兼容实现
// （repository.S3ImageStorage），适用于 AWS S3 / Cloudflare R2 / 阿里云 OSS / MinIO 等。
type ImageStorage interface {
	// Save 把 data 以 key 存入对象存储，返回可下载的 URL（公开直链或 presigned 临时链接）。
	// contentType 为图片 MIME 类型，如 "image/png"。
	Save(ctx context.Context, key, contentType string, data []byte) (url string, err error)
}

// ImageURLDownloader 下载上游返回的图片 URL。实现必须自行执行公网/重定向/DNS
// 校验；默认实现复用 Codex 图片下载所用的安全客户端（HTTPS-only、拒绝回环/私网/
// 链路本地地址、逐跳校验重定向、只接受 png/jpeg/webp/gif）。
type ImageURLDownloader func(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error)

// ImageResultUploader 是 ImageStorage 的上层编排器（与具体厂商无关）：
// 把上游生图响应里的每张图片（b64_json 解码 / data URL 解码 / url 下载）转存到
// 对象存储，并把响应结果改写为只含短链接的紧凑 JSON，从而避免大 base64 落 Redis。
type ImageResultUploader struct {
	storage          ImageStorage
	download         ImageURLDownloader
	prefix           string
	maxDownloadBytes int64
}

// NewImageResultUploader 构造一个 uploader；storage 为 nil 时 Rewrite 直接透传。
// download 为 nil 时使用进程内共享的安全图片下载客户端。
func NewImageResultUploader(storage ImageStorage, prefix string, maxDownloadBytes int64, download ImageURLDownloader) *ImageResultUploader {
	if maxDownloadBytes <= 0 {
		maxDownloadBytes = defaultImageMaxDownloadBytes
	}
	if download == nil {
		download = downloadPublicImageURL
	}
	return &ImageResultUploader{
		storage:          storage,
		download:         download,
		prefix:           prefix,
		maxDownloadBytes: maxDownloadBytes,
	}
}

// downloadPublicImageURL 是默认的图片下载实现，复用 fork 既有的 Codex 图片下载器：
// validateCodexImageDownloadURL 做 HTTPS/公网/DNS 校验，defaultCodexImageDownloadHTTPClient
// 在 socket 层按真实连接 IP 拒绝非公网地址（防 DNS rebinding）并逐跳校验重定向，
// isAllowedCodexImageContent 只接受 png/jpeg/webp/gif 的字节嗅探结果。
// 不新建 http.Client，避免把上游响应里的不可信 URL 交给未加固的默认客户端。
func downloadPublicImageURL(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = defaultImageMaxDownloadBytes
	}
	if _, err := validateCodexImageDownloadURL(ctx, rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build download request: %w", err)
	}
	req.Header.Set("Accept", "image/*,*/*;q=0.8")
	resp, err := defaultCodexImageDownloadHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download image: %w", err)
	}
	if resp == nil || resp.Body == nil {
		return nil, errors.New("download image: empty response")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("download image: unexpected status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read image body: %w", err)
	}
	if len(data) == 0 {
		return nil, errors.New("download image: empty body")
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("downloaded image exceeds %d bytes", maxBytes)
	}
	if !isAllowedCodexImageContent(data) {
		return nil, fmt.Errorf("download image: content is not an image (%s)", http.DetectContentType(data))
	}
	return data, nil
}

// Rewrite 将 result（上游生图响应 JSON）里的每张图片转存到对象存储，
// 返回改写后的紧凑结果（data[i].url 指向对象存储，b64_json 被移除）。
// 任一图片转存失败即返回 error（调用方据此将任务标记为失败，绝不把大 blob 落 Redis）。
func (u *ImageResultUploader) Rewrite(ctx context.Context, taskID string, result json.RawMessage) (json.RawMessage, error) {
	if u == nil || u.storage == nil {
		return result, nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(result, &top); err != nil {
		return nil, fmt.Errorf("parse image response: %w", err)
	}
	rawData, ok := top["data"]
	if !ok {
		// 没有 data 数组（结构不符合预期），保持原样返回，交由上层决定。
		return result, nil
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(rawData, &items); err != nil {
		return nil, fmt.Errorf("parse image response data: %w", err)
	}
	if len(items) == 0 {
		return result, nil
	}
	for i, item := range items {
		data, contentType, err := u.fetchImageBytes(ctx, item)
		if err != nil {
			return nil, fmt.Errorf("image %d: %w", i, err)
		}
		key := u.buildKey(taskID, i, contentType)
		url, err := u.storage.Save(ctx, key, contentType, data)
		if err != nil {
			return nil, fmt.Errorf("image %d: upload to object storage: %w", i, err)
		}
		urlRaw, err := json.Marshal(url)
		if err != nil {
			return nil, fmt.Errorf("image %d: encode url: %w", i, err)
		}
		item["url"] = urlRaw
		delete(item, "b64_json")
		items[i] = item
	}
	newData, err := json.Marshal(items)
	if err != nil {
		return nil, fmt.Errorf("encode image response data: %w", err)
	}
	top["data"] = newData
	out, err := json.Marshal(top)
	if err != nil {
		return nil, fmt.Errorf("encode image response: %w", err)
	}
	return out, nil
}

func (u *ImageResultUploader) fetchImageBytes(ctx context.Context, item map[string]json.RawMessage) ([]byte, string, error) {
	// b64_json 优先：上游同时给出 b64_json 与 url 时以 b64_json 为准（AC184），
	// 避免为同一张图额外发起一次外网下载。
	if raw, ok := item["b64_json"]; ok {
		var b64 string
		if err := json.Unmarshal(raw, &b64); err == nil {
			if b64 = strings.TrimSpace(b64); b64 != "" {
				data, err := u.decodeBase64Image(b64)
				if err != nil {
					return nil, "", fmt.Errorf("decode b64_json: %w", err)
				}
				return data, detectImageContentType(data), nil
			}
		}
	}
	if raw, ok := item["url"]; ok {
		var rawURL string
		if err := json.Unmarshal(raw, &rawURL); err == nil {
			if rawURL = strings.TrimSpace(rawURL); rawURL != "" {
				if len(rawURL) >= len("data:") && strings.EqualFold(rawURL[:len("data:")], "data:") {
					return u.decodeImageDataURL(rawURL)
				}
				return u.downloadImage(ctx, rawURL)
			}
		}
	}
	return nil, "", errors.New("image item has neither b64_json nor url")
}

// decodeBase64Image 流式解码 b64_json，超过字节上限即拒绝，避免一次性展开超大字符串。
func (u *ImageResultUploader) decodeBase64Image(encoded string) ([]byte, error) {
	decoder := base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded))
	data, err := io.ReadAll(io.LimitReader(decoder, u.limit()+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > u.limit() {
		return nil, fmt.Errorf("decoded image exceeds %d bytes", u.limit())
	}
	return data, nil
}

// decodeImageDataURL 在本地校验并解码 data: URL（AC184：任务 offload 时不允许把
// data URL 当作外链交给下载器）。要求 image/* 媒体类型、base64 标记位于头部末尾，
// 并流式解码，超过上限即拒绝。
func (u *ImageResultUploader) decodeImageDataURL(rawURL string) ([]byte, string, error) {
	header, payload, ok := strings.Cut(rawURL[len("data:"):], ",")
	if !ok {
		return nil, "", errors.New("decode image data URL: missing comma separator")
	}

	parts := strings.Split(header, ";")
	if strings.TrimSpace(parts[0]) == "" {
		return nil, "", errors.New("decode image data URL: missing media type")
	}
	base64Index := len(parts) - 1
	if base64Index < 1 || !strings.EqualFold(strings.TrimSpace(parts[base64Index]), "base64") {
		for i := 1; i < base64Index; i++ {
			if strings.EqualFold(strings.TrimSpace(parts[i]), "base64") {
				return nil, "", errors.New("decode image data URL: base64 marker must be the final header token")
			}
		}
		return nil, "", errors.New("decode image data URL: payload is not base64 encoded")
	}
	for i := 1; i < base64Index; i++ {
		if strings.EqualFold(strings.TrimSpace(parts[i]), "base64") {
			return nil, "", errors.New("decode image data URL: duplicate base64 marker")
		}
	}
	mediaTypeHeader := strings.Join(parts[:base64Index], ";")
	declaredType, _, err := mime.ParseMediaType(mediaTypeHeader)
	if err != nil {
		return nil, "", fmt.Errorf("decode image data URL: invalid media type: %w", err)
	}
	declaredType = strings.ToLower(declaredType)
	if !strings.HasPrefix(declaredType, "image/") {
		return nil, "", fmt.Errorf("decode image data URL: media type %q is not an image", declaredType)
	}

	decoder := base64.NewDecoder(base64.StdEncoding, strings.NewReader(payload))
	data, err := io.ReadAll(io.LimitReader(decoder, u.limit()+1))
	if err != nil {
		return nil, "", fmt.Errorf("decode image data URL base64 payload: %w", err)
	}
	if int64(len(data)) > u.limit() {
		return nil, "", fmt.Errorf("decoded image data URL exceeds %d bytes", u.limit())
	}

	contentType := detectedImageContentType(data)
	if contentType == "" {
		contentType = declaredType
	}
	return data, contentType, nil
}

func (u *ImageResultUploader) downloadImage(ctx context.Context, rawURL string) ([]byte, string, error) {
	download := u.download
	if download == nil {
		download = downloadPublicImageURL
	}
	data, err := download(ctx, rawURL, u.limit())
	if err != nil {
		return nil, "", err
	}
	if int64(len(data)) > u.limit() {
		return nil, "", fmt.Errorf("downloaded image exceeds %d bytes", u.limit())
	}
	contentType := detectedImageContentType(data)
	if contentType == "" {
		return nil, "", errors.New("download image: content is not an image")
	}
	return data, contentType, nil
}

func (u *ImageResultUploader) limit() int64 {
	if u == nil || u.maxDownloadBytes <= 0 {
		return defaultImageMaxDownloadBytes
	}
	return u.maxDownloadBytes
}

func (u *ImageResultUploader) buildKey(taskID string, index int, contentType string) string {
	return u.prefix + taskID + "-" + strconv.Itoa(index) + extensionForContentType(contentType)
}

func detectImageContentType(data []byte) string {
	if ct := detectedImageContentType(data); ct != "" {
		return ct
	}
	return "image/png"
}

func detectedImageContentType(data []byte) string {
	ct := strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0])
	if strings.HasPrefix(ct, "image/") {
		return ct
	}
	return ""
}

func extensionForContentType(ct string) string {
	switch {
	case strings.Contains(ct, "png"):
		return ".png"
	case strings.Contains(ct, "jpeg"), strings.Contains(ct, "jpg"):
		return ".jpg"
	case strings.Contains(ct, "webp"):
		return ".webp"
	case strings.Contains(ct, "gif"):
		return ".gif"
	case strings.Contains(ct, "avif"):
		return ".avif"
	default:
		return ".png"
	}
}
