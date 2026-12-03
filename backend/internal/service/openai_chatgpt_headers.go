package service

import (
	"net/http"
	"strings"
)

// setOpenAIChatGPTAccountHeaders 根据账号凭据在出站 ChatGPT 请求头中设置或删除 x-openai-fedramp 头。
// 如果账号是 PAT 且标记为 FedRAMP，则设置 x-openai-fedramp:true；否则删除该头。
// 本函数适用于所有 ChatGPT 内部接口出站路径：gateway、WS、account test、compact、usage、reset quota 等。
// 如果 account 为 nil，header 保持原样不改变。
func setOpenAIChatGPTAccountHeaders(h http.Header, account *Account) {
	if h == nil {
		return
	}

	if account == nil {
		// No account info means we cannot determine FedRAMP status; leave header unchanged
		return
	}

	// 仅对 OpenAI OAuth 账号处理
	if !account.IsOpenAIOAuth() {
		h.Del("x-openai-fedramp")
		return
	}

	// 读取凭据中的 FedRAMP 标记
	isFedRAMP := account.GetCredentialAsBool("chatgpt_account_is_fedramp")

	if isFedRAMP {
		h.Set("x-openai-fedramp", "true")
	} else {
		h.Del("x-openai-fedramp")
	}
}

// GetCredentialAsBool 读取凭据中的布尔字段，不存在或格式非法时返回 false。
func (a *Account) GetCredentialAsBool(key string) bool {
	if a == nil || a.Credentials == nil {
		return false
	}

	val, ok := a.Credentials[key]
	if !ok {
		return false
	}

	switch v := val.(type) {
	case bool:
		return v
	case string:
		// 支持字符串 "true"/"false"，大小写不敏感
		return strings.EqualFold(strings.TrimSpace(v), "true")
	default:
		return false
	}
}
