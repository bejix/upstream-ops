// Gemini generateContent → OpenAI Chat Completions：
//   - 请求：Gemini 客户端以 Chat 为中转（GeminiToOpenAIRequest）
//   - 响应：Gemini 上游的非流式响应转回 Chat（GeminiToOpenAIResponse）
package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
)

// GeminiToOpenAIRequest 将 Gemini generateContent 请求转为 OpenAI chat/completions。
// model 为空时取 body.model（网关从 URL 注入）。
func GeminiToOpenAIRequest(body []byte, model string, stream bool) ([]byte, error) {
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("invalid gemini request: %w", err)
	}
	if model == "" {
		model, _ = in["model"].(string)
	}
	out := map[string]any{
		"model":  GeminiModelID(model),
		"stream": stream,
	}

	var messages []any
	if sys := geminiObject(in, "systemInstruction", "system_instruction"); sys != nil {
		if text := geminiPartsText(sys["parts"]); text != "" {
			messages = append(messages, map[string]any{"role": "system", "content": text})
		}
	}
	ids := &geminiToolIDs{pending: map[string][]string{}}
	for _, raw := range geminiContentsList(in) {
		content, _ := raw.(map[string]any)
		if content == nil {
			continue
		}
		role, _ := content["role"].(string)
		parts, _ := content["parts"].([]any)
		switch strings.ToLower(role) {
		case "model", "assistant":
			if msg := geminiModelPartsToChat(parts, ids); msg != nil {
				messages = append(messages, msg)
			}
		default: // user / function / tool / 空
			messages = append(messages, geminiUserPartsToChat(parts, ids)...)
		}
	}
	out["messages"] = messages

	if gc := geminiObject(in, "generationConfig", "generation_config"); gc != nil {
		geminiGenerationConfigToChat(gc, out)
	}
	if effort := geminiIntentToOpenAIEffort(GeminiRequestIntent(in)); effort != "" {
		out["reasoning_effort"] = effort
	}

	tools := geminiToolsToChat(in["tools"])
	if fcc := geminiObject(geminiObject(in, "toolConfig", "tool_config"), "functionCallingConfig", "function_calling_config"); fcc != nil && len(tools) > 0 {
		choice, allowed := geminiFunctionCallingToChat(fcc)
		if len(allowed) > 1 {
			tools = filterChatToolsByName(tools, allowed)
		}
		if choice != nil {
			out["tool_choice"] = choice
		}
	}
	if len(tools) > 0 {
		out["tools"] = tools
	}
	return json.Marshal(out)
}

// geminiIntentToOpenAIEffort Gemini thinkingConfig → reasoning_effort：
// thinkingBudget=0 不下发 none（老 OpenAI 模型不支持），-1 动态交给上游默认。
func geminiIntentToOpenAIEffort(intent ReasoningIntent) string {
	if intent.Mode == ReasoningNone {
		return ""
	}
	return intent.OpenAIEffort()
}

// geminiContentsList contents 通常是数组；个别客户端直接给单个 Content 对象。
func geminiContentsList(in map[string]any) []any {
	switch v := in["contents"].(type) {
	case []any:
		return v
	case map[string]any:
		return []any{v}
	}
	return nil
}

// geminiPartsText 拼接 parts 里的非 thought 文本。
func geminiPartsText(raw any) string {
	parts, _ := raw.([]any)
	var b strings.Builder
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if pm == nil || geminiPartIsThought(pm) {
			continue
		}
		if t, ok := pm["text"].(string); ok && t != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(t)
		}
	}
	return b.String()
}

func geminiPartIsThought(pm map[string]any) bool {
	thought, _ := pm["thought"].(bool)
	return thought
}

// geminiPartSignature 取 part 上的 thoughtSignature（Gemini 3 多轮工具调用必须原样回传）。
func geminiPartSignature(pm map[string]any) string {
	_, v := geminiField(pm, "thoughtSignature", "thought_signature")
	s, _ := v.(string)
	return s
}

// geminiToolIDs Gemini 的 functionCall / functionResponse 可以没有 id；按名字排队生成确定性 id，
// 让后续 functionResponse 能对上前面的 functionCall。
type geminiToolIDs struct {
	next    int
	pending map[string][]string
}

func (t *geminiToolIDs) callID(fc map[string]any) string {
	name, _ := fc["name"].(string)
	id, _ := fc["id"].(string)
	if id == "" {
		t.next++
		id = fmt.Sprintf("call_gemini_%d", t.next)
	}
	t.pending[name] = append(t.pending[name], id)
	return id
}

func (t *geminiToolIDs) responseID(fr map[string]any) string {
	name, _ := fr["name"].(string)
	queue := t.pending[name]
	if id, _ := fr["id"].(string); id != "" {
		for i, q := range queue {
			if q == id {
				t.pending[name] = append(queue[:i:i], queue[i+1:]...)
				break
			}
		}
		return id
	}
	if len(queue) > 0 {
		t.pending[name] = queue[1:]
		return queue[0]
	}
	t.next++
	return fmt.Sprintf("call_gemini_%d", t.next)
}

// geminiModelPartsToChat model 回合 → assistant 消息；thought 部分不回放，functionCall 的签名放进 extra_content。
func geminiModelPartsToChat(parts []any, ids *geminiToolIDs) map[string]any {
	var text strings.Builder
	var toolCalls []any
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if pm == nil || geminiPartIsThought(pm) {
			continue
		}
		if t, ok := pm["text"].(string); ok {
			text.WriteString(t)
		}
		fc := geminiObject(pm, "functionCall", "function_call")
		if fc == nil {
			continue
		}
		name, _ := fc["name"].(string)
		args := fc["args"]
		if args == nil {
			args = map[string]any{}
		}
		argsJSON, _ := json.Marshal(args)
		tc := map[string]any{
			"id":   ids.callID(fc),
			"type": "function",
			"function": map[string]any{
				"name":      name,
				"arguments": string(argsJSON),
			},
		}
		if sig := geminiPartSignature(pm); sig != "" {
			tc["extra_content"] = geminiSignatureExtra(sig)
		}
		toolCalls = append(toolCalls, tc)
	}
	if text.Len() == 0 && len(toolCalls) == 0 {
		return nil
	}
	msg := map[string]any{"role": "assistant"}
	if text.Len() > 0 {
		msg["content"] = text.String()
	} else {
		msg["content"] = nil
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	return msg
}

// geminiSignatureExtra Chat tool_call 上携带 Gemini thoughtSignature 的约定位置（与 Google OpenAI 兼容层一致）。
func geminiSignatureExtra(sig string) map[string]any {
	return map[string]any{"google": map[string]any{"thought_signature": sig}}
}

// geminiUserPartsToChat user 回合 → 若干 tool 消息（functionResponse）+ 一条 user 消息。
// tool 消息必须紧跟 assistant 的 tool_calls，所以排在同一回合的文本之前。
func geminiUserPartsToChat(parts []any, ids *geminiToolIDs) []any {
	var out []any
	var content []any
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if pm == nil {
			continue
		}
		if fr := geminiObject(pm, "functionResponse", "function_response"); fr != nil {
			out = append(out, map[string]any{
				"role":         "tool",
				"tool_call_id": ids.responseID(fr),
				"content":      geminiFunctionResponseText(fr["response"]),
			})
			continue
		}
		if geminiPartIsThought(pm) {
			continue
		}
		if t, ok := pm["text"].(string); ok && t != "" {
			content = append(content, map[string]any{"type": "text", "text": t})
		}
		if inline := geminiObject(pm, "inlineData", "inline_data"); inline != nil {
			if part := geminiInlineDataToChat(inline); part != nil {
				content = append(content, part)
			}
		}
		if file := geminiObject(pm, "fileData", "file_data"); file != nil {
			if part := geminiFileDataToChat(file); part != nil {
				content = append(content, part)
			}
		}
	}
	if len(content) == 0 {
		return out
	}
	msg := map[string]any{"role": "user", "content": content}
	// 只有一段文本时用字符串，兼容不支持数组 content 的 OpenAI 兼容上游
	if len(content) == 1 {
		if part, _ := content[0].(map[string]any); part["type"] == "text" {
			msg["content"] = part["text"]
		}
	}
	return append(out, msg)
}

// geminiFunctionResponseText functionResponse.response → tool 消息文本：
// 只有一个 result / output / content 字符串时取原文，否则整段 JSON。
func geminiFunctionResponseText(resp any) string {
	if m, ok := resp.(map[string]any); ok && len(m) == 1 {
		for _, k := range []string{"result", "output", "content"} {
			if s, ok := m[k].(string); ok {
				return s
			}
		}
	}
	if s, ok := resp.(string); ok {
		return s
	}
	if resp == nil {
		return ""
	}
	raw, _ := json.Marshal(resp)
	return string(raw)
}

func geminiMimeType(m map[string]any) string {
	_, v := geminiField(m, "mimeType", "mime_type")
	s, _ := v.(string)
	return strings.ToLower(strings.TrimSpace(s))
}

// geminiInlineDataToChat inlineData → image_url（data URL）/ input_audio / file.file_data。
func geminiInlineDataToChat(inline map[string]any) map[string]any {
	data, _ := inline["data"].(string)
	if data == "" {
		return nil
	}
	mime := geminiMimeType(inline)
	if mime == "" {
		mime = "application/octet-stream"
	}
	dataURL := "data:" + mime + ";base64," + data
	switch {
	case strings.HasPrefix(mime, "image/"):
		return map[string]any{"type": "image_url", "image_url": map[string]any{"url": dataURL}}
	case strings.HasPrefix(mime, "audio/"):
		return map[string]any{"type": "input_audio", "input_audio": map[string]any{"data": data, "format": audioFormatFromMime(mime)}}
	default:
		file := map[string]any{"file_data": dataURL}
		if ext := extensionFromMime(mime); ext != "" {
			file["filename"] = "file" + ext
		}
		return map[string]any{"type": "file", "file": file}
	}
}

// geminiFileDataToChat fileData（URI 引用）：图片转 image_url；Chat 没有按 URI 引用其它文件的通用写法，退化为文本说明。
func geminiFileDataToChat(file map[string]any) map[string]any {
	_, v := geminiField(file, "fileUri", "file_uri")
	uri, _ := v.(string)
	if uri == "" {
		return nil
	}
	mime := geminiMimeType(file)
	if mime == "" || strings.HasPrefix(mime, "image/") {
		return map[string]any{"type": "image_url", "image_url": map[string]any{"url": uri}}
	}
	return map[string]any{"type": "text", "text": fmt.Sprintf("[file: %s (%s)]", uri, mime)}
}

func audioFormatFromMime(mime string) string {
	switch mime {
	case "audio/mpeg", "audio/mp3":
		return "mp3"
	case "audio/wav", "audio/x-wav", "audio/wave":
		return "wav"
	}
	if i := strings.Index(mime, "/"); i >= 0 {
		return strings.TrimPrefix(mime[i+1:], "x-")
	}
	return "wav"
}

func extensionFromMime(mime string) string {
	switch mime {
	case "application/pdf":
		return ".pdf"
	case "text/plain":
		return ".txt"
	case "text/csv":
		return ".csv"
	case "application/json":
		return ".json"
	}
	return ""
}

// geminiGenerationConfigToChat generationConfig → Chat 采样与输出参数。
func geminiGenerationConfigToChat(gc map[string]any, out map[string]any) {
	copyNum := func(dst string, keys ...string) {
		if _, v := geminiField(gc, keys...); v != nil {
			if f, ok := asFloat(v); ok {
				out[dst] = f
			}
		}
	}
	copyInt := func(dst string, keys ...string) {
		if _, v := geminiField(gc, keys...); v != nil {
			if n, ok := asInt(v); ok {
				out[dst] = n
			}
		}
	}
	copyNum("temperature", "temperature")
	copyNum("top_p", "topP", "top_p")
	copyNum("presence_penalty", "presencePenalty", "presence_penalty")
	copyNum("frequency_penalty", "frequencyPenalty", "frequency_penalty")
	copyInt("max_tokens", "maxOutputTokens", "max_output_tokens")
	copyInt("seed", "seed")
	if _, v := geminiField(gc, "candidateCount", "candidate_count"); v != nil {
		if n, ok := asInt(v); ok && n > 1 {
			out["n"] = n
		}
	}
	if _, v := geminiField(gc, "stopSequences", "stop_sequences"); v != nil {
		if stop := normalizeStop(v); len(stop) > 0 {
			out["stop"] = stop
		}
	}
	_, mimeRaw := geminiField(gc, "responseMimeType", "response_mime_type")
	mime, _ := mimeRaw.(string)
	var schema any
	if _, v := geminiField(gc, "responseJsonSchema", "response_json_schema"); v != nil {
		schema = v
	} else if _, v := geminiField(gc, "responseSchema", "response_schema"); v != nil {
		schema = geminiSchemaToJSONSchema(v)
	}
	if schema != nil {
		out["response_format"] = map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   "response",
				"schema": schema,
			},
		}
	} else if strings.EqualFold(strings.TrimSpace(mime), "application/json") {
		out["response_format"] = map[string]any{"type": "json_object"}
	}
}

// geminiSchemaToJSONSchema Gemini responseSchema / parameters（OpenAPI 子集，type 为大写枚举）→ JSON Schema。
// type 小写化；nullable 变成 type 数组；Gemini 专有的 propertyOrdering 去掉。
func geminiSchemaToJSONSchema(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		nullable := false
		for k, val := range t {
			switch k {
			case "type":
				s, ok := val.(string)
				if !ok {
					out[k] = val
					continue
				}
				s = strings.ToLower(strings.TrimSpace(s))
				if s != "" && s != "type_unspecified" {
					out[k] = s
				}
			case "nullable":
				nullable, _ = val.(bool)
			case "propertyOrdering", "property_ordering":
			default:
				out[k] = geminiSchemaToJSONSchema(val)
			}
		}
		if nullable {
			if s, ok := out["type"].(string); ok {
				out["type"] = []any{s, "null"}
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = geminiSchemaToJSONSchema(item)
		}
		return out
	default:
		return v
	}
}

// geminiToolsToChat tools[].functionDeclarations → Chat function tools。
// googleSearch / codeExecution 等 Gemini 内置工具在 Chat 中没有对应，丢弃。
func geminiToolsToChat(raw any) []any {
	tools, _ := raw.([]any)
	var out []any
	for _, t := range tools {
		tm, _ := t.(map[string]any)
		if tm == nil {
			continue
		}
		_, declsRaw := geminiField(tm, "functionDeclarations", "function_declarations")
		decls, _ := declsRaw.([]any)
		for _, d := range decls {
			dm, _ := d.(map[string]any)
			if dm == nil {
				continue
			}
			name, _ := dm["name"].(string)
			if name == "" {
				continue
			}
			var params any
			if _, v := geminiField(dm, "parametersJsonSchema", "parameters_json_schema"); v != nil {
				params = v
			} else if _, v := geminiField(dm, "parameters"); v != nil {
				params = geminiSchemaToJSONSchema(v)
			}
			fn := map[string]any{
				"name":       name,
				"parameters": normalizeToolParameters(params),
			}
			if desc, _ := dm["description"].(string); desc != "" {
				fn["description"] = desc
			}
			out = append(out, map[string]any{"type": "function", "function": fn})
		}
	}
	return out
}

// geminiFunctionCallingToChat functionCallingConfig → tool_choice：
// AUTO / VALIDATED → auto；NONE → none；ANY → required，只允许一个函数时指定该函数。
func geminiFunctionCallingToChat(fcc map[string]any) (choice any, allowed []string) {
	_, namesRaw := geminiField(fcc, "allowedFunctionNames", "allowed_function_names")
	if names, ok := namesRaw.([]any); ok {
		for _, n := range names {
			if s, ok := n.(string); ok && strings.TrimSpace(s) != "" {
				allowed = append(allowed, strings.TrimSpace(s))
			}
		}
	}
	mode, _ := fcc["mode"].(string)
	switch strings.ToUpper(strings.TrimSpace(mode)) {
	case "NONE":
		return "none", nil
	case "ANY":
		if len(allowed) == 1 {
			return map[string]any{"type": "function", "function": map[string]any{"name": allowed[0]}}, allowed
		}
		return "required", allowed
	case "AUTO", "VALIDATED":
		return "auto", nil
	}
	return nil, nil
}

func filterChatToolsByName(tools []any, names []string) []any {
	keep := make(map[string]struct{}, len(names))
	for _, n := range names {
		keep[n] = struct{}{}
	}
	out := make([]any, 0, len(tools))
	for _, t := range tools {
		tm, _ := t.(map[string]any)
		fn, _ := tm["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if _, ok := keep[name]; ok {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return tools
	}
	return out
}

// GeminiToOpenAIResponse 将 Gemini 非流式响应（GenerateContentResponse）转为 chat.completion。
func GeminiToOpenAIResponse(body []byte, model string) ([]byte, error) {
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("invalid gemini response: %w", err)
	}
	if _, ok := in["error"].(map[string]any); ok {
		return GeminiErrorToOpenAI(body)
	}
	if mv, _ := in["modelVersion"].(string); mv != "" && model == "" {
		model = mv
	}
	id, _ := in["responseId"].(string)
	if id == "" {
		id = generateResponsesStreamID("chatcmpl-")
	}
	cands, _ := in["candidates"].([]any)
	choices := make([]any, 0, len(cands))
	for i, raw := range cands {
		cand, _ := raw.(map[string]any)
		if cand == nil {
			continue
		}
		idx := i
		if v, ok := asInt(cand["index"]); ok {
			idx = v
		}
		msg, hasTool := geminiCandidateToChatMessage(cand)
		finish, _ := cand["finishReason"].(string)
		choices = append(choices, map[string]any{
			"index":         idx,
			"message":       msg,
			"finish_reason": geminiFinishToOpenAI(finish, hasTool),
		})
	}
	if len(choices) == 0 {
		// 无候选：通常是 promptFeedback.blockReason 拦截
		finish := "stop"
		if pf, ok := in["promptFeedback"].(map[string]any); ok {
			if br, _ := pf["blockReason"].(string); br != "" {
				finish = "content_filter"
			}
		}
		choices = append(choices, map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": ""},
			"finish_reason": finish,
		})
	}
	out := map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": 0,
		"model":   model,
		"choices": choices,
	}
	if um, ok := in["usageMetadata"].(map[string]any); ok {
		out["usage"] = geminiUsageToOpenAI(um)
	}
	return json.Marshal(out)
}

// geminiCandidateToChatMessage 候选 → assistant 消息：thought 文本进 reasoning_content，
// functionCall 进 tool_calls（签名放 extra_content.google.thought_signature），inlineData 进 images。
func geminiCandidateToChatMessage(cand map[string]any) (map[string]any, bool) {
	content, _ := cand["content"].(map[string]any)
	parts, _ := content["parts"].([]any)
	var text, reasoning strings.Builder
	var toolCalls, images []any
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if pm == nil {
			continue
		}
		if t, ok := pm["text"].(string); ok {
			if geminiPartIsThought(pm) {
				reasoning.WriteString(t)
			} else {
				text.WriteString(t)
			}
		}
		if fc := geminiObject(pm, "functionCall", "function_call"); fc != nil {
			toolCalls = append(toolCalls, geminiFunctionCallToChat(fc, pm, -1))
		}
		if image := geminiInlineImageToChat(pm); image != nil {
			images = append(images, image)
		}
	}
	msg := map[string]any{"role": "assistant", "content": text.String()}
	if len(toolCalls) > 0 && text.Len() == 0 {
		msg["content"] = nil
	}
	if reasoning.Len() > 0 {
		msg["reasoning_content"] = reasoning.String()
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	if len(images) > 0 {
		msg["images"] = images
	}
	return msg, len(toolCalls) > 0
}

// geminiInlineImageToChat 模型输出的 inlineData（图片生成）→ Chat message.images 项。
func geminiInlineImageToChat(pm map[string]any) map[string]any {
	inline := geminiObject(pm, "inlineData", "inline_data")
	if inline == nil {
		return nil
	}
	data, _ := inline["data"].(string)
	if data == "" {
		return nil
	}
	mime := geminiMimeType(inline)
	if mime == "" {
		mime = "image/png"
	}
	return map[string]any{
		"type":      "image_url",
		"image_url": map[string]any{"url": "data:" + mime + ";base64," + data},
	}
}

// geminiFunctionCallToChat functionCall part → Chat tool_call；index>=0 时带流式 index。
func geminiFunctionCallToChat(fc, part map[string]any, index int) map[string]any {
	name, _ := fc["name"].(string)
	id, _ := fc["id"].(string)
	if id == "" {
		id = generateResponsesStreamID("call_")
	}
	args := fc["args"]
	if args == nil {
		args = map[string]any{}
	}
	argsJSON, _ := json.Marshal(args)
	tc := map[string]any{
		"id":   id,
		"type": "function",
		"function": map[string]any{
			"name":      name,
			"arguments": string(argsJSON),
		},
	}
	if index >= 0 {
		tc["index"] = index
	}
	if sig := geminiPartSignature(part); sig != "" {
		tc["extra_content"] = geminiSignatureExtra(sig)
	}
	return tc
}

// geminiContentFilterReasons Gemini 因安全 / 政策截断的 finishReason。
var geminiContentFilterReasons = map[string]struct{}{
	"SAFETY": {}, "RECITATION": {}, "BLOCKLIST": {}, "PROHIBITED_CONTENT": {},
	"SPII": {}, "IMAGE_SAFETY": {}, "IMAGE_PROHIBITED_CONTENT": {},
}

// geminiFinishToOpenAI Gemini finishReason → Chat finish_reason；有工具调用时为 tool_calls。
func geminiFinishToOpenAI(reason string, hasTool bool) string {
	reason = strings.ToUpper(strings.TrimSpace(reason))
	if _, ok := geminiContentFilterReasons[reason]; ok {
		return "content_filter"
	}
	if hasTool {
		return "tool_calls"
	}
	if reason == "MAX_TOKENS" {
		return "length"
	}
	return "stop"
}

// geminiUsageToOpenAI usageMetadata → Chat usage：
// prompt_tokens = promptTokenCount（已含缓存）+ toolUsePromptTokenCount；
// completion_tokens = candidatesTokenCount + thoughtsTokenCount（Gemini 的候选数不含思考）。
func geminiUsageToOpenAI(um map[string]any) map[string]any {
	prompt := mapIntValue(um, "promptTokenCount") + mapIntValue(um, "toolUsePromptTokenCount")
	thoughts := mapIntValue(um, "thoughtsTokenCount")
	completion := mapIntValue(um, "candidatesTokenCount") + thoughts
	total := mapIntValue(um, "totalTokenCount")
	if total == 0 {
		total = prompt + completion
	}
	usage := map[string]any{
		"prompt_tokens":     prompt,
		"completion_tokens": completion,
		"total_tokens":      total,
	}
	if cached := mapIntValue(um, "cachedContentTokenCount"); cached > 0 {
		usage["prompt_tokens_details"] = map[string]any{"cached_tokens": cached}
	}
	if thoughts > 0 {
		usage["completion_tokens_details"] = map[string]any{"reasoning_tokens": thoughts}
	}
	return usage
}

func mapIntValue(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	n, _ := asInt(m[key])
	if n < 0 {
		return 0
	}
	return n
}

// GeminiErrorToOpenAI Gemini 错误体 {"error":{"code","message","status"}} → OpenAI 错误体。
func GeminiErrorToOpenAI(body []byte) ([]byte, error) {
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	errObj, _ := in["error"].(map[string]any)
	if errObj == nil {
		return nil, fmt.Errorf("not a gemini error body")
	}
	msg, _ := errObj["message"].(string)
	if msg == "" {
		msg = "upstream error"
	}
	status, _ := errObj["status"].(string)
	out := map[string]any{
		"message": msg,
		"type":    geminiStatusToOpenAIType(status),
	}
	if status != "" {
		out["code"] = status
	}
	return json.Marshal(map[string]any{"error": out})
}

func geminiStatusToOpenAIType(status string) string {
	switch strings.ToUpper(status) {
	case "INVALID_ARGUMENT", "FAILED_PRECONDITION", "OUT_OF_RANGE", "NOT_FOUND":
		return "invalid_request_error"
	case "UNAUTHENTICATED":
		return "authentication_error"
	case "PERMISSION_DENIED":
		return "permission_error"
	case "RESOURCE_EXHAUSTED":
		return "rate_limit_error"
	}
	return "api_error"
}
