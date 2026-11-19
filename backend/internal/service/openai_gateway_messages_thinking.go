package service

import (
	"encoding/json"

	"github.com/gin-gonic/gin"
)

const messagesThinkingAccountKey = "openai_compat_messages_thinking_account"

type messagesThinkingAccountState struct {
	id    int64
	grok  bool
	strip bool
}

// prepareMessagesThinkingForAccount latches stripping after an account switch
// in this request. Later retries must not restore the original ciphertext.
func prepareMessagesThinkingForAccount(c *gin.Context, account *Account, body []byte) ([]byte, error) {
	if c == nil || account == nil {
		return body, nil
	}
	value, _ := c.Get(messagesThinkingAccountKey)
	previous, exists := value.(messagesThinkingAccountState)
	next := messagesThinkingAccountState{id: account.ID, grok: account.IsGrok(), strip: previous.strip}
	if exists && previous.id != next.id && (previous.grok || next.grok) {
		next.strip = true
	}
	c.Set(messagesThinkingAccountKey, next)
	if !next.strip {
		return body, nil
	}
	return stripMessagesThinkingForFailover(body)
}

func stripMessagesThinkingForFailover(body []byte) ([]byte, error) {
	var req map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &req); err != nil {
		return nil, err
	}
	messages, _ := req["messages"].([]any)
	keptMessages := messages[:0]
	changed := false
	for _, rawMessage := range messages {
		message, _ := rawMessage.(map[string]any)
		if content, ok := message["content"].([]any); ok {
			keptBlocks := content[:0]
			for _, rawBlock := range content {
				block, _ := rawBlock.(map[string]any)
				typ, _ := block["type"].(string)
				switch typ {
				case "thinking", "redacted_thinking":
					changed = true
				default:
					keptBlocks = append(keptBlocks, rawBlock)
				}
			}
			if len(keptBlocks) != len(content) {
				if len(keptBlocks) == 0 {
					continue
				}
				message["content"] = keptBlocks
			}
		}
		keptMessages = append(keptMessages, rawMessage)
	}
	if !changed {
		return body, nil
	}
	req["messages"] = keptMessages
	return json.Marshal(req)
}
