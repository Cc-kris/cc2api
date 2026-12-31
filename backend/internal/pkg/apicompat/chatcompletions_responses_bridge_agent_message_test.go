package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// #6887：Codex multi_agent_v2 用 agent_message 条目在父线程与子智能体之间传递任务和回复，
// 任务正文放在 encrypted_content 片段里（自定义 provider 下为明文）。chat 上游没有对应条目，
// 桥必须把它按原顺序拼成一条 user 消息，否则子智能体收不到任务。
func TestResponsesToChatCompletionsRequest_AgentMessageBecomesUserMessage(t *testing.T) {
	req := &ResponsesRequest{
		Model: "glm-5.3",
		Input: json.RawMessage(`[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>cwd</environment_context>"}]},
			{"type":"agent_message","id":"amsg_1","author":"/root","recipient":"/root/alpha_task","content":[
				{"type":"input_text","text":"Message Type: NEW_TASK\nTask name: /root/alpha_task\nSender: /root\nPayload:\n"},
				{"type":"encrypted_content","encrypted_content":"Reply with the single word: ALPHA"}
			]},
			{"type":"reasoning","encrypted_content":"opaque-reasoning-fixture","summary":[{"type":"summary_text","text":"just answer"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ALPHA"}]},
			{"type":"agent_message","id":"amsg_2","author":"/root/alpha_task","recipient":"/root","content":"Message Type: FINAL_ANSWER\nTask name: /root\nSender: /root/alpha_task\nPayload:\nALPHA"}
		]`),
	}

	out, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	require.Len(t, out.Messages, 4)

	require.Equal(t, "user", out.Messages[0].Role)
	require.Equal(t, "user", out.Messages[1].Role, "父线程发来的任务要成为 user 消息")
	require.JSONEq(t, `"Message Type: NEW_TASK\nTask name: /root/alpha_task\nSender: /root\nPayload:\nReply with the single word: ALPHA"`, string(out.Messages[1].Content), "信封与 encrypted_content 里的正文要按原顺序拼接")
	require.Equal(t, "assistant", out.Messages[2].Role)
	require.JSONEq(t, `"ALPHA"`, string(out.Messages[2].Content))
	require.Equal(t, "just answer", out.Messages[2].ReasoningContent)
	require.Equal(t, "user", out.Messages[3].Role, "子智能体回给父线程的消息同样是 user 消息")
	require.JSONEq(t, `"Message Type: FINAL_ANSWER\nTask name: /root\nSender: /root/alpha_task\nPayload:\nALPHA"`, string(out.Messages[3].Content))
	require.Empty(t, out.Messages[3].ReasoningContent)
	wire, err := json.Marshal(out)
	require.NoError(t, err)
	require.NotContains(t, string(wire), "opaque-reasoning-fixture")
}

func TestResponsesToChatCompletionsRequest_AgentMessageWithoutTextIsSkipped(t *testing.T) {
	req := &ResponsesRequest{
		Model: "glm-5.3",
		Input: json.RawMessage(`[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},
			{"type":"agent_message","author":"/root","recipient":"/root/a","content":[]},
			{"type":"agent_message","author":"/root","recipient":"/root/a"},
			{"type":"agent_message","author":"/root","recipient":"/root/a","content":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}
		]`),
	}

	out, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	require.Len(t, out.Messages, 1, "没有文本正文的 agent_message 不产生消息")
	require.Equal(t, "user", out.Messages[0].Role)
}

func TestResponsesToChatCompletionsRequest_AgentMessageTwoTurnMixedOrderAndOpaqueReasoning(t *testing.T) {
	req := &ResponsesRequest{
		Model: "glm-5.3",
		Input: json.RawMessage(`[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"turn-1 user"}]},
			{"type":"agent_message","id":"amsg_t1","author":"/root","recipient":"/root/worker","content":[
				{"type":"input_text","text":"[T1-ENV] "},
				{"type":"text","text":"step=1 "},
				{"type":"input_image","image_url":"data:image/png;base64,AA=="},
				{"type":"encrypted_content","encrypted_content":"do-alpha"}
			]},
			{"type":"reasoning","encrypted_content":"CIPHER_T1_MUST_NOT_LEAK","summary":[{"type":"summary_text","text":"plan alpha"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"alpha done"}]},
			{"type":"agent_message","id":"amsg_img_only","author":"/root/worker","recipient":"/root","content":[
				{"type":"input_image","image_url":"data:image/png;base64,BB=="}
			]},
			{"type":"agent_message","id":"amsg_t2","author":"/root/worker","recipient":"/root","content":[
				{"type":"input_text","text":"[T2-REPLY] "},
				{"type":"encrypted_content","encrypted_content":"continue-beta"}
			]},
			{"type":"reasoning","encrypted_content":"CIPHER_T2_ONLY_MUST_NOT_LEAK"},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"beta done"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"turn-2 follow-up"}]}
		]`),
	}

	out, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	require.Len(t, out.Messages, 6, "纯图片 agent_message 跳过，其余两轮混合消息保持原序")

	require.Equal(t, "user", out.Messages[0].Role)
	require.JSONEq(t, `"turn-1 user"`, string(out.Messages[0].Content))

	require.Equal(t, "user", out.Messages[1].Role)
	require.JSONEq(t, `"[T1-ENV] step=1 do-alpha"`, string(out.Messages[1].Content))
	require.Empty(t, out.Messages[1].ReasoningContent)

	require.Equal(t, "assistant", out.Messages[2].Role)
	require.JSONEq(t, `"alpha done"`, string(out.Messages[2].Content))
	require.Equal(t, "plan alpha", out.Messages[2].ReasoningContent)

	require.Equal(t, "user", out.Messages[3].Role)
	require.JSONEq(t, `"[T2-REPLY] continue-beta"`, string(out.Messages[3].Content))
	require.Empty(t, out.Messages[3].ReasoningContent)

	require.Equal(t, "assistant", out.Messages[4].Role)
	require.JSONEq(t, `"beta done"`, string(out.Messages[4].Content))
	require.Empty(t, out.Messages[4].ReasoningContent, "仅有 encrypted_content 且无 summary 的 reasoning 不可解密或跨 agent_message 串味")

	require.Equal(t, "user", out.Messages[5].Role)
	require.JSONEq(t, `"turn-2 follow-up"`, string(out.Messages[5].Content))

	wire, err := json.Marshal(out)
	require.NoError(t, err)
	require.NotContains(t, string(wire), "CIPHER_T1_MUST_NOT_LEAK")
	require.NotContains(t, string(wire), "CIPHER_T2_ONLY_MUST_NOT_LEAK")
}
