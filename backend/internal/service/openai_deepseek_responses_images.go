package service

import (
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/tidwall/sjson"
)

// normalizeDeepSeekResponsesRequestBody 适配无状态 CN Responses 端点：
// 强制 store=false 并清除 previous_response_id（DeepSeek / Kimi 官方
// Responses 均不支持服务端状态存储，携带这些字段会被拒绝）。
//
// DeepSeek 另需把 Codex/OpenAI 的 input_image.image_url 写成线上 serde
// 要求的 url 字段；openai 平台但 base_url 指向 api.deepseek.com 的映射
// 账号同样走这条出站改写（Codex 贴图会 422 missing field url）。
// 去重也适用于原生 Responses DeepSeek 账号的自定义 relay，但不向 relay 添加官方字段别名。
// 非 CN / 非 DeepSeek 上游原样返回。
func normalizeDeepSeekResponsesRequestBody(account *Account, body []byte) []byte {
	if account == nil {
		return body
	}
	applyStateless := account.UsesNativeResponsesForDomesticProvider()
	aliasImages := shouldAliasDeepSeekResponsesInputImages(account)
	dedupeImages := aliasImages || (applyStateless && account.Platform == PlatformDeepSeek)
	if !applyStateless && !dedupeImages {
		return body
	}

	normalized := body
	if applyStateless {
		patched, err := sjson.SetBytes(normalized, "store", false)
		if err != nil {
			return body
		}
		normalized = patched
		if stripped, err := sjson.DeleteBytes(normalized, "previous_response_id"); err == nil {
			normalized = stripped
		}
	}

	var requestBody map[string]any
	if err := decodeOpenAIJSONUseNumber(normalized, &requestBody); err != nil {
		return normalized
	}
	input, exists := requestBody["input"]
	if !exists {
		return normalized
	}

	changed := false
	if liftedInput, lifted := apicompat.LiftResponsesToolOutputMedia(input); lifted {
		requestBody["input"] = liftedInput
		input = liftedInput
		changed = true
	}
	if aliasImages {
		if aliased, aliasedChanged := aliasDeepSeekResponsesInputImages(input); aliasedChanged {
			requestBody["input"] = aliased
			input = aliased
			changed = true
		}
	}
	if dedupeImages {
		if deduped, dedupedChanged := dedupeDeepSeekResponsesInputImages(input); dedupedChanged {
			requestBody["input"] = deduped
			changed = true
		}
	}
	if !changed {
		return normalized
	}
	rebuilt, err := marshalOpenAIUpstreamJSON(requestBody)
	if err != nil {
		return normalized
	}
	return rebuilt
}

func shouldAliasDeepSeekResponsesInputImages(account *Account) bool {
	if account == nil {
		return false
	}
	baseURL := account.GetOpenAIBaseURLForProtocol(OpenAIAPIProtocolResponses)
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	return err == nil && parsed != nil && strings.EqualFold(parsed.Hostname(), "api.deepseek.com")
}

// aliasDeepSeekResponsesInputImages 把图片 part 改写成 DeepSeek 能反序列化
// 的形状：type=input_image，同时带字符串字段 image_url 与 url。
// 文档与部分 400 提 image_url；线上 serde 要求 url。只发其中一个都会踩坑。
// 仅有 file_id、没有可用 URL 的 part 原样保留。
func aliasDeepSeekResponsesInputImages(input any) (any, bool) {
	items, ok := asDeepSeekResponsesSlice(input)
	if !ok {
		return input, false
	}
	changed := false
	for i, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if aliasDeepSeekResponsesInputItem(item) {
			items[i] = item
			changed = true
		}
	}
	if !changed {
		return input, false
	}
	return items, true
}

func aliasDeepSeekResponsesInputItem(item map[string]any) bool {
	changed := aliasDeepSeekResponsesImagePart(item)
	if content, exists := item["content"]; exists {
		if rewritten, did := aliasDeepSeekResponsesContent(content); did {
			item["content"] = rewritten
			changed = true
		}
	}
	if output, exists := item["output"]; exists {
		if rewritten, did := aliasDeepSeekResponsesContent(output); did {
			item["output"] = rewritten
			changed = true
		}
	}
	return changed
}

func aliasDeepSeekResponsesContent(content any) (any, bool) {
	parts, ok := asDeepSeekResponsesSlice(content)
	if !ok {
		return content, false
	}
	changed := false
	for i, raw := range parts {
		part, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if aliasDeepSeekResponsesImagePart(part) {
			parts[i] = part
			changed = true
		}
	}
	if !changed {
		return content, false
	}
	return parts, true
}

func aliasDeepSeekResponsesImagePart(part map[string]any) bool {
	partType := strings.TrimSpace(stringValue(part["type"]))
	switch partType {
	case "input_image", "image_url", "image":
	default:
		return false
	}
	imageURL := extractDeepSeekResponsesImageURL(part)
	if imageURL == "" {
		return false
	}
	changed := false
	if partType != "input_image" {
		part["type"] = "input_image"
		changed = true
	}
	if current, ok := part["image_url"].(string); !ok || strings.TrimSpace(current) != imageURL {
		part["image_url"] = imageURL
		changed = true
	}
	if current, ok := part["url"].(string); !ok || strings.TrimSpace(current) != imageURL {
		part["url"] = imageURL
		changed = true
	}
	return changed
}

func extractDeepSeekResponsesImageURL(part map[string]any) string {
	if imageURL := deepSeekResponsesURLValue(part["url"]); imageURL != "" {
		return imageURL
	}
	if imageURL := deepSeekResponsesURLValue(part["image_url"]); imageURL != "" {
		return imageURL
	}
	if imageURL := deepSeekResponsesURLValue(part["image"]); imageURL != "" {
		return imageURL
	}
	source, ok := part["source"].(map[string]any)
	if !ok {
		return ""
	}
	if imageURL := deepSeekResponsesURLValue(source["url"]); imageURL != "" {
		return imageURL
	}
	data := strings.TrimSpace(stringValue(source["data"]))
	if data == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(data), "data:") {
		return data
	}
	mediaType := strings.TrimSpace(stringValue(source["media_type"]))
	if mediaType == "" {
		mediaType = "image/png"
	}
	return "data:" + mediaType + ";base64," + data
}

func deepSeekResponsesURLValue(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		if imageURL := strings.TrimSpace(stringValue(typed["url"])); imageURL != "" {
			return imageURL
		}
		return strings.TrimSpace(stringValue(typed["image_url"]))
	default:
		return ""
	}
}

// dedupeDeepSeekResponsesInputImages 让同一张图片在上游负载里只出现一次：
// 按已归一化的 URL 记录首次出现的图片 part，之后重复的 part 从所在的
// content/output 数组中移除。不同图片互不影响；仅有 file_id 的 part 不参与。
// 去重不靠删除字段，保留下来的图片仍保留该上游所用的字段。
func dedupeDeepSeekResponsesInputImages(input any) (any, bool) {
	items, ok := asDeepSeekResponsesSlice(input)
	if !ok {
		return input, false
	}
	seen := make(map[string]struct{})
	changed := false
	kept := make([]any, 0, len(items))
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			kept = append(kept, raw)
			continue
		}
		if dropDeepSeekDuplicateImagePart(item, seen) {
			changed = true
			continue
		}
		for _, field := range []string{"content", "output"} {
			value, exists := item[field]
			if !exists {
				continue
			}
			parts, ok := asDeepSeekResponsesSlice(value)
			if !ok {
				continue
			}
			filtered, did := dropDeepSeekDuplicateImageParts(parts, seen)
			if did {
				item[field] = filtered
				changed = true
			}
		}
		kept = append(kept, item)
	}
	if !changed {
		return input, false
	}
	return kept, true
}

func dropDeepSeekDuplicateImageParts(parts []any, seen map[string]struct{}) ([]any, bool) {
	kept := make([]any, 0, len(parts))
	changed := false
	for _, raw := range parts {
		if part, ok := raw.(map[string]any); ok && dropDeepSeekDuplicateImagePart(part, seen) {
			changed = true
			continue
		}
		kept = append(kept, raw)
	}
	return kept, changed
}

// dropDeepSeekDuplicateImagePart 返回 true 表示该 part 是已出现过的图片，应被丢弃。
// 首次出现的图片会登记到 seen 中。
func dropDeepSeekDuplicateImagePart(part map[string]any, seen map[string]struct{}) bool {
	if strings.TrimSpace(stringValue(part["type"])) != "input_image" {
		return false
	}
	imageURL := extractDeepSeekResponsesImageURL(part)
	if imageURL == "" {
		return false
	}
	if _, dup := seen[imageURL]; dup {
		return true
	}
	seen[imageURL] = struct{}{}
	return false
}

func asDeepSeekResponsesSlice(value any) ([]any, bool) {
	switch items := value.(type) {
	case []any:
		return items, true
	case []map[string]any:
		out := make([]any, len(items))
		for i := range items {
			out[i] = items[i]
		}
		return out, true
	default:
		return nil, false
	}
}
