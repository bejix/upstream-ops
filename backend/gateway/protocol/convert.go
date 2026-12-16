// 协议转换统一入口（请求 / 非流式响应 / 流式响应）。
// 内部调用各方向具体实现；gateway 侧通过 protocol_bridge 使用本文件。
package protocol

import "encoding/json"

// ConvertRequest 按入站/上游协议方向转换请求 body。
// 无对应转换器时返回原 body 与 converted=false（调用方可仍改 path）。
// Responses→Anthropic 经 Chat 中间态；Gemini 与其它协议互转都以 Chat 为中转。
func ConvertRequest(inbound, upstream Kind, body []byte, model string, stream bool) (out []byte, converted bool, err error) {
	in := NormalizeKind(inbound)
	up := NormalizeKind(upstream)
	out = body

	switch {
	case in == KindGemini && up == KindGemini:
		converted = false
	case in == KindGemini:
		out, err = geminiRequestToUpstream(body, up, model, stream)
		converted = true
	case up == KindGemini:
		out, err = requestToGemini(in, body, model, stream)
		converted = true
	case IsOpenAIFamily(in) && in != KindOpenAIResponses && up == KindAnthropic:
		out, err = OpenAIToAnthropicRequest(out, model, stream)
		converted = true
	case in == KindAnthropic && (up == KindOpenAIChat || up == KindOpenAI):
		out, err = AnthropicToOpenAIRequest(out, model, stream)
		converted = true
	case IsOpenAIFamily(in) && in != KindOpenAIResponses && up == KindOpenAIResponses:
		out, err = OpenAIChatToResponsesRequest(out, model, stream)
		converted = true
	case in == KindAnthropic && up == KindOpenAIResponses:
		out, err = AnthropicToResponsesRequest(out, model, stream)
		converted = true
	case in == KindOpenAIResponses && (up == KindOpenAIChat || up == KindOpenAI):
		out, err = ResponsesToOpenAIChatRequest(out, model, stream)
		converted = true
	case in == KindOpenAIResponses && up == KindAnthropic:
		chat, e2 := ResponsesToOpenAIChatRequest(out, model, stream)
		if e2 != nil {
			return nil, false, e2
		}
		out, err = OpenAIToAnthropicRequest(chat, model, stream)
		converted = true
	case in == KindOpenAIResponses && up == KindOpenAIResponses:
		converted = false
	default:
		converted = NeedsBodyConvert(in, up)
	}
	if err != nil {
		return nil, false, err
	}
	return out, converted, nil
}

// ConvertResponse 将上游非流式响应转回客户端协议。
// 失败或无转换器时返回原 body。
func ConvertResponse(inbound, upstream Kind, body []byte, model string) []byte {
	if len(body) == 0 {
		return body
	}
	in := NormalizeKind(inbound)
	up := NormalizeKind(upstream)

	var out []byte
	var err error
	switch {
	case in == KindGemini && up == KindGemini:
		return body
	case in == KindGemini:
		chat := body
		switch up {
		case KindAnthropic:
			chat, err = AnthropicToOpenAIResponse(body, model)
		case KindOpenAIResponses:
			chat, err = ResponsesToOpenAIChatResponse(body, model)
		}
		if err == nil {
			out, err = OpenAIToGeminiResponse(chat, model)
		}
	case up == KindGemini:
		var chat []byte
		chat, err = GeminiToOpenAIResponse(body, model)
		if err == nil {
			switch in {
			case KindAnthropic:
				out, err = OpenAIToAnthropicResponse(chat, model)
			case KindOpenAIResponses:
				out, err = OpenAIChatToResponsesResponse(chat, model)
			default:
				out = chat
			}
		}
	case IsOpenAIFamily(in) && in != KindOpenAIResponses && up == KindAnthropic:
		out, err = AnthropicToOpenAIResponse(body, model)
	case in == KindAnthropic && IsOpenAIFamily(up) && up != KindOpenAIResponses:
		out, err = OpenAIToAnthropicResponse(body, model)
	case IsOpenAIFamily(in) && in != KindOpenAIResponses && up == KindOpenAIResponses:
		out, err = ResponsesToOpenAIChatResponse(body, model)
	case in == KindAnthropic && up == KindOpenAIResponses:
		out, err = ResponsesToAnthropicResponse(body, model)
	case in == KindOpenAIResponses && (up == KindOpenAIChat || up == KindOpenAI):
		out, err = OpenAIChatToResponsesResponse(body, model)
	case in == KindOpenAIResponses && up == KindAnthropic:
		chat, e2 := AnthropicToOpenAIResponse(body, model)
		if e2 != nil {
			return body
		}
		out, err = OpenAIChatToResponsesResponse(chat, model)
	default:
		return body
	}
	if err != nil || len(out) == 0 {
		return body
	}
	return out
}

// ConvertStreamResponse 将上游流式响应（SSE/缓冲）转回客户端协议。
// wrapChatAsOpenAISSE 用于把完整 chat JSON 包成 OpenAI SSE；可为 nil 则原样返回 chat JSON。
// tryExtractJSON 从可能的 SSE 缓冲取 JSON 对象；nil 时用 body 本身。
func ConvertStreamResponse(
	inbound, upstream Kind,
	body []byte,
	model string,
	wrapChatAsOpenAISSE func([]byte) []byte,
	tryExtractJSON func([]byte) []byte,
) []byte {
	if len(body) == 0 {
		return body
	}
	in := NormalizeKind(inbound)
	up := NormalizeKind(upstream)
	if wrapChatAsOpenAISSE == nil {
		wrapChatAsOpenAISSE = func(b []byte) []byte { return b }
	}
	if tryExtractJSON == nil {
		tryExtractJSON = func(b []byte) []byte { return b }
	}

	switch {
	case in == KindGemini && up == KindGemini:
		return body
	case in == KindGemini:
		chatSSE := body
		switch up {
		case KindAnthropic:
			chatSSE = AnthropicSSEToOpenAISSE(body, model)
		case KindOpenAIResponses:
			chat, err := ResponsesStreamOrJSONToOpenAIChat(body, model)
			if err != nil {
				return body
			}
			chatSSE = wrapChatAsOpenAISSE(chat)
		}
		return ChatSSEToGeminiSSE(chatSSE, model)
	case up == KindGemini:
		chatSSE := GeminiSSEToOpenAISSE(body, model)
		switch in {
		case KindAnthropic:
			return OpenAISSEToAnthropicSSE(chatSSE, model)
		case KindOpenAIResponses:
			conv := NewChatToResponsesStream(model)
			var frames [][]byte
			for _, data := range ChatSSEDataPayloads([][]byte{chatSSE}) {
				frames = append(frames, conv.FeedData(data)...)
			}
			frames = append(frames, conv.Close()...)
			return JoinSSEFrames(frames)
		}
		return chatSSE
	case IsOpenAIFamily(in) && in != KindOpenAIResponses && up == KindAnthropic:
		return AnthropicSSEToOpenAISSE(body, model)
	case in == KindAnthropic && IsOpenAIFamily(up) && up != KindOpenAIResponses:
		return OpenAISSEToAnthropicSSE(body, model)
	case IsOpenAIFamily(in) && in != KindOpenAIResponses && up == KindOpenAIResponses:
		if chat, err := ResponsesStreamOrJSONToOpenAIChat(body, model); err == nil {
			return wrapChatAsOpenAISSE(chat)
		}
		return body
	case in == KindAnthropic && up == KindOpenAIResponses:
		if sse, err := ResponsesStreamOrJSONToAnthropicSSE(body, model); err == nil && len(sse) > 0 {
			return sse
		}
		return body
	case in == KindOpenAIResponses && up == KindOpenAIChat:
		if chat := tryExtractJSON(body); len(chat) > 0 {
			if out, err := OpenAIChatToResponsesResponse(chat, model); err == nil {
				return out
			}
		}
		return body
	case in == KindOpenAIResponses && up == KindAnthropic:
		chatSSE := AnthropicSSEToOpenAISSE(body, model)
		if chat := tryExtractJSON(chatSSE); len(chat) > 0 {
			if out, err := OpenAIChatToResponsesResponse(chat, model); err == nil {
				return out
			}
		}
		return body
	default:
		return body
	}
}

// geminiRequestToUpstream Gemini 请求 → 其它上游协议（经 Chat 中转）。
func geminiRequestToUpstream(body []byte, up Kind, model string, stream bool) ([]byte, error) {
	chat, err := GeminiToOpenAIRequest(body, model, stream)
	if err != nil {
		return nil, err
	}
	switch up {
	case KindOpenAIResponses:
		return OpenAIChatToResponsesRequest(chat, model, stream)
	case KindAnthropic:
		out, err := OpenAIToAnthropicRequest(chat, model, stream)
		if err != nil {
			return nil, err
		}
		// Chat 只能带档位；Anthropic 的 budget_tokens 直接用 Gemini 原始意图（精确预算，0 为关闭）
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		if intent := GeminiRequestIntent(in); intent.IsSet() {
			return ApplyReasoningIntent(KindAnthropic, out, intent)
		}
		return out, nil
	default:
		return chat, nil
	}
}

// requestToGemini 其它客户端协议 → Gemini 上游（经 Chat 中转）。
func requestToGemini(in Kind, body []byte, model string, stream bool) ([]byte, error) {
	chat := body
	var intent ReasoningIntent
	var err error
	switch in {
	case KindAnthropic:
		chat, err = AnthropicToOpenAIRequest(body, model, stream)
		var raw map[string]any
		if json.Unmarshal(body, &raw) == nil {
			intent = AnthropicRequestIntent(raw)
		}
	case KindOpenAIResponses:
		chat, err = ResponsesToOpenAIChatRequest(body, model, stream)
	}
	if err != nil {
		return nil, err
	}
	out, err := OpenAIToGeminiRequest(chat, model, stream)
	if err != nil {
		return nil, err
	}
	// Anthropic 的 budget_tokens / disabled 比 Chat 档位更精确，覆盖一次
	if intent.IsSet() {
		return ApplyReasoningIntentForModel(KindGemini, out, intent, model)
	}
	return out, nil
}
