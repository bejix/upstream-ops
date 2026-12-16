// OpenAI Chat Completions → Gemini generateContent：
//   - 响应：Gemini 客户端以 Chat 为中转时，把 chat.completion 转回 GenerateContentResponse（OpenAIToGeminiResponse）
//   - 请求：Gemini 上游时，把 Chat 请求转成 generateContent 请求体（OpenAIToGeminiRequest）
package protocol

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strings"
)

// GeminiSkipThoughtSignature Gemini 3 认可的占位签名：历史里的 functionCall 不是 Gemini 产生（或签名在中转中丢失）时使用，
// 避免多轮工具调用因缺签名被 400 拒绝。
const GeminiSkipThoughtSignature = "skip_thought_signature_validator"

// StripGeminiTransportFields 去掉网关注入的 model / stream：Gemini 原生请求体不认识这两个字段（会 400）。
func StripGeminiTransportFields(body []byte) []byte {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body
	}
	_, hasModel := obj["model"]
	_, hasStream := obj["stream"]
	if !hasModel && !hasStream {
		return body
	}
	delete(obj, "model")
	delete(obj, "stream")
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// OpenAIToGeminiResponse 将 chat.completion 转为 Gemini GenerateContentResponse。
func OpenAIToGeminiResponse(body []byte, model string) ([]byte, error) {
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("invalid openai response: %w", err)
	}
	if _, ok := in["error"]; ok {
		return OpenAIErrorToGemini(body, 0), nil
	}
	if model == "" {
		model, _ = in["model"].(string)
	}
	choices, _ := in["choices"].([]any)
	cands := make([]any, 0, len(choices))
	for i, raw := range choices {
		ch, _ := raw.(map[string]any)
		if ch == nil {
			continue
		}
		idx := i
		if v, ok := asInt(ch["index"]); ok {
			idx = v
		}
		msg, _ := ch["message"].(map[string]any)
		finish, _ := ch["finish_reason"].(string)
		cands = append(cands, map[string]any{
			"content": map[string]any{
				"role":  "model",
				"parts": chatMessageToGeminiParts(msg),
			},
			"finishReason": openAIFinishToGemini(finish),
			"index":        idx,
		})
	}
	out := map[string]any{
		"candidates":   cands,
		"modelVersion": GeminiModelID(model),
	}
	if id, _ := in["id"].(string); id != "" {
		out["responseId"] = id
	}
	if u, ok := in["usage"].(map[string]any); ok {
		out["usageMetadata"] = openAIUsageToGemini(u)
	}
	return json.Marshal(out)
}

// chatMessageToGeminiParts assistant 消息 → Gemini parts：reasoning_content 为 thought 文本，
// tool_calls 为 functionCall（extra_content.google.thought_signature 还原为 thoughtSignature），images 为 inlineData。
func chatMessageToGeminiParts(msg map[string]any) []any {
	var parts []any
	if msg == nil {
		return []any{map[string]any{"text": ""}}
	}
	for _, key := range []string{"reasoning_content", "reasoning"} {
		if r, ok := msg[key].(string); ok && r != "" {
			parts = append(parts, map[string]any{"text": r, "thought": true})
			break
		}
	}
	if text := contentToPlainText(msg["content"]); text != "" {
		parts = append(parts, map[string]any{"text": text})
	}
	if images, ok := msg["images"].([]any); ok {
		for _, raw := range images {
			if part := chatImageToGeminiPart(raw); part != nil {
				parts = append(parts, part)
			}
		}
	}
	if tcs, ok := msg["tool_calls"].([]any); ok {
		for _, raw := range tcs {
			tc, _ := raw.(map[string]any)
			if part := chatToolCallToGeminiPart(tc); part != nil {
				parts = append(parts, part)
			}
		}
	}
	if len(parts) == 0 {
		parts = []any{map[string]any{"text": ""}}
	}
	return parts
}

func chatImageToGeminiPart(raw any) map[string]any {
	im, _ := raw.(map[string]any)
	iu, _ := im["image_url"].(map[string]any)
	url, _ := iu["url"].(string)
	if mt, data, ok := parseDataURL(url); ok {
		return map[string]any{"inlineData": map[string]any{"mimeType": mt, "data": data}}
	}
	return nil
}

// chatToolCallSignature 读取 Chat tool_call 上携带的 Gemini 签名（兼容几种常见位置）。
func chatToolCallSignature(tc map[string]any) string {
	if extra, ok := tc["extra_content"].(map[string]any); ok {
		if g, ok := extra["google"].(map[string]any); ok {
			if s, _ := g["thought_signature"].(string); s != "" {
				return s
			}
		}
	}
	if fn, ok := tc["function"].(map[string]any); ok {
		if extra, ok := fn["extra_content"].(map[string]any); ok {
			if g, ok := extra["google"].(map[string]any); ok {
				if s, _ := g["thought_signature"].(string); s != "" {
					return s
				}
			}
		}
	}
	for _, k := range []string{"thought_signature", "thoughtSignature"} {
		if s, _ := tc[k].(string); s != "" {
			return s
		}
	}
	return ""
}

// chatToolCallToGeminiPart Chat tool_call → functionCall part。
func chatToolCallToGeminiPart(tc map[string]any) map[string]any {
	if tc == nil {
		return nil
	}
	fn, _ := tc["function"].(map[string]any)
	name, _ := fn["name"].(string)
	if name == "" {
		return nil
	}
	argsRaw, _ := fn["arguments"].(string)
	call := map[string]any{
		"name": name,
		"args": parseToolArguments(argsRaw),
	}
	if id, _ := tc["id"].(string); id != "" {
		call["id"] = id
	}
	part := map[string]any{"functionCall": call}
	if sig := chatToolCallSignature(tc); sig != "" {
		part["thoughtSignature"] = sig
	}
	return part
}

// parseToolArguments Chat 的 arguments 字符串 → Gemini args 对象；非对象 JSON 包在 params 里。
func parseToolArguments(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]any{}
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err == nil && obj != nil {
		return obj
	}
	return map[string]any{"params": raw}
}

// openAIFinishToGemini Chat finish_reason → Gemini finishReason。
func openAIFinishToGemini(fr string) string {
	switch strings.ToLower(strings.TrimSpace(fr)) {
	case "", "stop", "tool_calls", "function_call":
		return "STOP"
	case "length":
		return "MAX_TOKENS"
	case "content_filter":
		return "SAFETY"
	default:
		return "OTHER"
	}
}

// openAIUsageToGemini Chat / Responses usage → usageMetadata：
// promptTokenCount 与 OpenAI prompt_tokens 一样已含缓存，cachedContentTokenCount 只是其中的明细；
// candidatesTokenCount 不含思考（completion - reasoning），thoughtsTokenCount 单列。
func openAIUsageToGemini(u map[string]any) map[string]any {
	prompt := firstUsageInt(u, "prompt_tokens", "input_tokens")
	completion := firstUsageInt(u, "completion_tokens", "output_tokens")
	reasoning := 0
	for _, k := range []string{"completion_tokens_details", "output_tokens_details"} {
		if d, ok := u[k].(map[string]any); ok {
			if n := mapIntValue(d, "reasoning_tokens"); n > 0 {
				reasoning = n
				break
			}
		}
	}
	cached := 0
	for _, k := range []string{"prompt_tokens_details", "input_tokens_details"} {
		if d, ok := u[k].(map[string]any); ok {
			if n := mapIntValue(d, "cached_tokens"); n > 0 {
				cached = n
				break
			}
		}
	}
	candidates := completion - reasoning
	if candidates < 0 {
		candidates = 0
	}
	total := firstUsageInt(u, "total_tokens")
	if total == 0 {
		total = prompt + completion
	}
	out := map[string]any{
		"promptTokenCount":     prompt,
		"candidatesTokenCount": candidates,
		"totalTokenCount":      total,
	}
	if reasoning > 0 {
		out["thoughtsTokenCount"] = reasoning
	}
	if cached > 0 {
		out["cachedContentTokenCount"] = cached
	}
	return out
}

func firstUsageInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if n := mapIntValue(m, k); n > 0 {
			return n
		}
	}
	return 0
}

// GeminiStatusForHTTP HTTP 状态码 → Google API 错误 status。
func GeminiStatusForHTTP(code int) string {
	switch code {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusConflict:
		return "ABORTED"
	case http.StatusRequestEntityTooLarge:
		return "OUT_OF_RANGE"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusNotImplemented:
		return "UNIMPLEMENTED"
	case http.StatusServiceUnavailable, http.StatusBadGateway:
		return "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	}
	if code >= 400 && code < 500 {
		return "FAILED_PRECONDITION"
	}
	return "INTERNAL"
}

// GeminiErrorObject Gemini 错误体的 error 对象。
func GeminiErrorObject(code int, message string) map[string]any {
	if code <= 0 {
		code = http.StatusInternalServerError
	}
	if message == "" {
		message = http.StatusText(code)
	}
	return map[string]any{
		"code":    code,
		"message": message,
		"status":  GeminiStatusForHTTP(code),
	}
}

// OpenAIErrorToGemini 任意上游错误体（OpenAI / Anthropic / 纯文本）→ Gemini 错误体。
// 已经是 Gemini 形态（error.status 为字符串）时原样返回；code 缺省用 HTTP 状态码。
func OpenAIErrorToGemini(body []byte, httpStatus int) []byte {
	code := httpStatus
	message := strings.TrimSpace(string(body))
	var in map[string]any
	if json.Unmarshal(body, &in) == nil && in != nil {
		message = ""
		if errObj, ok := in["error"].(map[string]any); ok {
			if s, ok := errObj["status"].(string); ok && s != "" {
				if _, ok := asInt(errObj["code"]); ok {
					return body
				}
			}
			message, _ = errObj["message"].(string)
			if code <= 0 {
				if n, ok := asInt(errObj["code"]); ok && n >= 400 {
					code = n
				}
			}
		} else if s, ok := in["error"].(string); ok {
			message = s
		}
		if message == "" {
			message, _ = in["message"].(string)
		}
	}
	if code <= 0 {
		code = http.StatusInternalServerError
	}
	out, _ := json.Marshal(map[string]any{"error": GeminiErrorObject(code, message)})
	return out
}

// OpenAIToGeminiRequest 将 OpenAI chat/completions 请求转为 Gemini generateContent 请求体（不含 model / stream，二者在 URL 上）。
func OpenAIToGeminiRequest(body []byte, model string, stream bool) ([]byte, error) {
	_ = stream // Gemini 的流式由 :streamGenerateContent 路径决定
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("invalid openai request: %w", err)
	}
	if model == "" {
		model, _ = in["model"].(string)
	}
	levelStyle := geminiModelThinkingStyle(model) == geminiThinkingLevelStyle

	out := map[string]any{}
	var systemTexts []string
	var contents []any
	toolNames := map[string]string{}
	messages, _ := in["messages"].([]any)
	for _, raw := range messages {
		msg, _ := raw.(map[string]any)
		if msg == nil {
			continue
		}
		role, _ := msg["role"].(string)
		switch role {
		case "system", "developer":
			if text := contentToPlainText(msg["content"]); strings.TrimSpace(text) != "" {
				systemTexts = append(systemTexts, text)
			}
		case "assistant":
			var parts []any
			if text := contentToPlainText(msg["content"]); text != "" {
				parts = append(parts, map[string]any{"text": text})
			}
			signedFirst := false
			if tcs, ok := msg["tool_calls"].([]any); ok {
				for _, rawTC := range tcs {
					tc, _ := rawTC.(map[string]any)
					part := chatToolCallToGeminiPart(tc)
					if part == nil {
						continue
					}
					call := part["functionCall"].(map[string]any)
					if id, _ := call["id"].(string); id != "" {
						toolNames[id] = call["name"].(string)
					}
					// Gemini 3 只校验每步第一个 functionCall 的签名；缺失时补占位签名
					if _, has := part["thoughtSignature"]; has {
						signedFirst = true
					} else if levelStyle && !signedFirst {
						part["thoughtSignature"] = GeminiSkipThoughtSignature
						signedFirst = true
					}
					parts = append(parts, part)
				}
			}
			if len(parts) > 0 {
				contents = append(contents, map[string]any{"role": "model", "parts": parts})
			}
		case "tool", "function":
			id, _ := msg["tool_call_id"].(string)
			name := toolNames[id]
			if name == "" {
				name, _ = msg["name"].(string)
			}
			resp := map[string]any{"name": name, "response": toolContentToGeminiResponse(msg["content"])}
			if id != "" {
				resp["id"] = id
			}
			contents = append(contents, map[string]any{
				"role":  "user",
				"parts": []any{map[string]any{"functionResponse": resp}},
			})
		default: // user
			if parts := chatContentToGeminiParts(msg["content"]); len(parts) > 0 {
				contents = append(contents, map[string]any{"role": "user", "parts": parts})
			}
		}
	}
	out["contents"] = mergeConsecutiveGeminiContents(contents)
	if len(systemTexts) > 0 {
		out["systemInstruction"] = map[string]any{
			"parts": []any{map[string]any{"text": strings.Join(systemTexts, "\n\n")}},
		}
	}

	gc := chatToGeminiGenerationConfig(in)
	if len(gc) > 0 {
		out["generationConfig"] = gc
	}

	if decls := chatToolsToGeminiDeclarations(in["tools"]); len(decls) > 0 {
		out["tools"] = []any{map[string]any{"functionDeclarations": decls}}
		if fcc := chatToolChoiceToGemini(in["tool_choice"]); fcc != nil {
			out["toolConfig"] = map[string]any{"functionCallingConfig": fcc}
		}
	}

	// reasoning_effort → thinkingConfig（按模型族写 budget 或 level），开启时同时打开 includeThoughts 让思考摘要回到 reasoning_content
	applyGeminiThinking(out, OpenAIChatRequestIntent(in), model, true)
	return json.Marshal(out)
}

// toolContentToGeminiResponse tool 消息内容 → functionResponse.response：JSON 对象原样，其它包在 result 里。
func toolContentToGeminiResponse(content any) map[string]any {
	text := contentToPlainText(content)
	if s, ok := content.(string); ok {
		text = s
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &obj); err == nil && obj != nil {
		return obj
	}
	return map[string]any{"result": text}
}

// chatContentToGeminiParts user 内容 → Gemini parts：text / image_url / input_audio / file。
func chatContentToGeminiParts(content any) []any {
	switch c := content.(type) {
	case string:
		if c == "" {
			return nil
		}
		return []any{map[string]any{"text": c}}
	case []any:
		var parts []any
		for _, raw := range c {
			pm, _ := raw.(map[string]any)
			if pm == nil {
				continue
			}
			switch pm["type"] {
			case "text", "input_text":
				if t, _ := pm["text"].(string); t != "" {
					parts = append(parts, map[string]any{"text": t})
				}
			case "image_url", "input_image":
				url := extractChatImageURL(pm)
				if part := urlToGeminiPart(url, "image/jpeg"); part != nil {
					parts = append(parts, part)
				}
			case "input_audio":
				ia, _ := pm["input_audio"].(map[string]any)
				data, _ := ia["data"].(string)
				format, _ := ia["format"].(string)
				if data != "" {
					parts = append(parts, map[string]any{"inlineData": map[string]any{"mimeType": audioMimeFromFormat(format), "data": data}})
				}
			case "file":
				file, _ := pm["file"].(map[string]any)
				if fd, _ := file["file_data"].(string); fd != "" {
					if part := urlToGeminiPart(fd, "application/pdf"); part != nil {
						parts = append(parts, part)
					}
				} else if fid, _ := file["file_id"].(string); strings.HasPrefix(fid, "http") {
					parts = append(parts, map[string]any{"fileData": map[string]any{"mimeType": mimeFromURL(fid, "application/pdf"), "fileUri": fid}})
				}
			}
		}
		return parts
	}
	return nil
}

// urlToGeminiPart data URL → inlineData；http(s) URL → fileData。
func urlToGeminiPart(url, fallbackMime string) map[string]any {
	if url == "" {
		return nil
	}
	if mt, data, ok := parseDataURL(url); ok {
		return map[string]any{"inlineData": map[string]any{"mimeType": mt, "data": data}}
	}
	return map[string]any{"fileData": map[string]any{"mimeType": mimeFromURL(url, fallbackMime), "fileUri": url}}
}

func mimeFromURL(url, fallback string) string {
	u := strings.ToLower(url)
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	switch path.Ext(u) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".heic":
		return "image/heic"
	case ".pdf":
		return "application/pdf"
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".mp4":
		return "video/mp4"
	}
	return fallback
}

func audioMimeFromFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "wav":
		return "audio/wav"
	case "mp3":
		return "audio/mpeg"
	default:
		return "audio/" + strings.ToLower(strings.TrimSpace(format))
	}
}

// mergeConsecutiveGeminiContents 合并相邻同角色的 Content（并行工具调用的多个 functionResponse 必须在同一回合）。
func mergeConsecutiveGeminiContents(contents []any) []any {
	out := make([]any, 0, len(contents))
	for _, raw := range contents {
		c, _ := raw.(map[string]any)
		if c == nil {
			continue
		}
		if n := len(out); n > 0 {
			prev := out[n-1].(map[string]any)
			if prev["role"] == c["role"] {
				prevParts, _ := prev["parts"].([]any)
				parts, _ := c["parts"].([]any)
				prev["parts"] = append(append([]any{}, prevParts...), parts...)
				continue
			}
		}
		out = append(out, map[string]any{"role": c["role"], "parts": c["parts"]})
	}
	return out
}

// chatToGeminiGenerationConfig Chat 采样与输出参数 → generationConfig。
func chatToGeminiGenerationConfig(in map[string]any) map[string]any {
	gc := map[string]any{}
	if v, ok := asFloat(in["temperature"]); ok {
		gc["temperature"] = v
	}
	if v, ok := asFloat(in["top_p"]); ok {
		gc["topP"] = v
	}
	if v, ok := asFloat(in["presence_penalty"]); ok {
		gc["presencePenalty"] = v
	}
	if v, ok := asFloat(in["frequency_penalty"]); ok {
		gc["frequencyPenalty"] = v
	}
	if v, ok := asInt(in["max_completion_tokens"]); ok && v > 0 {
		gc["maxOutputTokens"] = v
	} else if v, ok := asInt(in["max_tokens"]); ok && v > 0 {
		gc["maxOutputTokens"] = v
	}
	if v, ok := asInt(in["seed"]); ok {
		gc["seed"] = v
	}
	if v, ok := asInt(in["n"]); ok && v > 1 {
		gc["candidateCount"] = v
	}
	if stop := normalizeStop(in["stop"]); len(stop) > 0 {
		gc["stopSequences"] = stop
	}
	if rf, ok := in["response_format"].(map[string]any); ok {
		switch rf["type"] {
		case "json_object":
			gc["responseMimeType"] = "application/json"
		case "json_schema":
			gc["responseMimeType"] = "application/json"
			if js, ok := rf["json_schema"].(map[string]any); ok && js["schema"] != nil {
				// responseJsonSchema 接受标准 JSON Schema，不必降级成 OpenAPI 子集
				gc["responseJsonSchema"] = js["schema"]
			}
		}
	}
	return gc
}

// chatToolsToGeminiDeclarations Chat function tools → functionDeclarations（parametersJsonSchema 承载完整 JSON Schema）。
func chatToolsToGeminiDeclarations(raw any) []any {
	tools, _ := raw.([]any)
	var decls []any
	for _, t := range tools {
		tm, _ := t.(map[string]any)
		if tm == nil {
			continue
		}
		if typ, _ := tm["type"].(string); typ != "" && typ != "function" {
			continue
		}
		fn, _ := tm["function"].(map[string]any)
		if fn == nil {
			fn = tm
		}
		name, _ := fn["name"].(string)
		if name == "" {
			continue
		}
		decl := map[string]any{
			"name":                 name,
			"parametersJsonSchema": normalizeToolParameters(fn["parameters"]),
		}
		if desc, _ := fn["description"].(string); desc != "" {
			decl["description"] = desc
		}
		decls = append(decls, decl)
	}
	return decls
}

// chatToolChoiceToGemini tool_choice → functionCallingConfig。parallel_tool_calls 不映射（Gemini 没有对应开关，
// 不像部分实现那样把 false 映射成 NONE 而整体关掉工具调用）。
func chatToolChoiceToGemini(tc any) map[string]any {
	switch v := tc.(type) {
	case string:
		switch v {
		case "none":
			return map[string]any{"mode": "NONE"}
		case "required", "any":
			return map[string]any{"mode": "ANY"}
		case "auto":
			return map[string]any{"mode": "AUTO"}
		}
	case map[string]any:
		name := ""
		if fn, ok := v["function"].(map[string]any); ok {
			name, _ = fn["name"].(string)
		}
		if name == "" {
			name, _ = v["name"].(string)
		}
		if name != "" {
			return map[string]any{"mode": "ANY", "allowedFunctionNames": []any{name}}
		}
	}
	return nil
}
