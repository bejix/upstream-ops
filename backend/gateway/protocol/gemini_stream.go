// Gemini 流式互转：
//   - ChatToGeminiStream：Chat SSE chunk → Gemini SSE chunk（Gemini 客户端以 Chat 为中转）
//   - GeminiToOpenAIStream：Gemini SSE chunk → Chat SSE chunk（Gemini 上游）
//
// Gemini 流没有 [DONE] 之类的终止事件：带 finishReason 的 chunk 即最后一块（通常同时带完整 usageMetadata）。
// 网关始终向 Gemini 上游请求 alt=sse；客户端未带 alt=sse 时由 gateway 侧把 SSE 帧改写为 JSON 数组。
package protocol

import (
	"encoding/json"
	"sort"
	"strings"
)

// geminiSSEFrame 编码一个 Gemini SSE 帧。
func geminiSSEFrame(payload any) []byte {
	raw, _ := json.Marshal(payload)
	var b strings.Builder
	b.WriteString("data: ")
	b.Write(raw)
	b.WriteString("\n\n")
	return []byte(b.String())
}

// GeminiChunkFinished Gemini chunk 是否带 finishReason（即流的最后一块）。
func GeminiChunkFinished(data string) bool {
	data = strings.TrimSpace(data)
	if data == "" || !strings.Contains(data, "finishReason") {
		return false
	}
	var chunk struct {
		Candidates []struct {
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
	}
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return false
	}
	for _, c := range chunk.Candidates {
		if strings.TrimSpace(c.FinishReason) != "" {
			return true
		}
	}
	return false
}

// GeminiChunkError Gemini 流中的错误 chunk（{"error":{...}}），返回错误消息。
func GeminiChunkError(data string) (string, bool) {
	data = strings.TrimSpace(data)
	if data == "" || !strings.Contains(data, "\"error\"") {
		return "", false
	}
	var chunk map[string]any
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return "", false
	}
	errObj, ok := chunk["error"].(map[string]any)
	if !ok {
		return "", false
	}
	msg, _ := errObj["message"].(string)
	if msg == "" {
		msg = "upstream stream failed"
	}
	return msg, true
}

// GeminiFrameIsTerminal 已写给 Gemini 客户端的 SSE 帧是否为流结束标记（finishReason 或错误）。
func GeminiFrameIsTerminal(frame []byte) bool {
	for _, ev := range parseSSEEvents(string(frame)) {
		if GeminiChunkFinished(ev.Data) {
			return true
		}
		if _, ok := GeminiChunkError(ev.Data); ok {
			return true
		}
	}
	return false
}

// ChatSSEDataPayloads 从一组 Chat SSE 帧中取出 data 载荷（含 [DONE]），用于把两级转换器串起来。
func ChatSSEDataPayloads(frames [][]byte) []string {
	var out []string
	for _, f := range frames {
		for _, block := range strings.Split(string(f), "\n\n") {
			var data []string
			for _, line := range strings.Split(block, "\n") {
				line = strings.TrimRight(line, "\r")
				if strings.HasPrefix(line, "data:") {
					data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
				}
			}
			if len(data) > 0 {
				out = append(out, strings.Join(data, "\n"))
			}
		}
	}
	return out
}

// ---------- Chat → Gemini ----------

type geminiPendingToolCall struct {
	id, name, signature string
	args                strings.Builder
}

// ChatToGeminiStream 将 OpenAI chat.completion.chunk 增量转为 Gemini chunk。
// 文本与思考即时转发；tool_calls 的 arguments 在 Chat 中是分片的，攒齐后在末块以完整 functionCall 输出。
type ChatToGeminiStream struct {
	Model string
	ID    string

	tools  map[int]*geminiPendingToolCall
	finish string
	usage  map[string]any
	done   bool
}

func NewChatToGeminiStream(model string) *ChatToGeminiStream {
	return &ChatToGeminiStream{Model: GeminiModelID(model), tools: map[int]*geminiPendingToolCall{}}
}

// FeedData 处理一个 Chat SSE data 载荷。
func (s *ChatToGeminiStream) FeedData(data string) [][]byte {
	if s == nil || s.done {
		return nil
	}
	data = strings.TrimSpace(data)
	if data == "" || data == "[DONE]" {
		return nil
	}
	var chunk map[string]any
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return nil
	}
	if id, _ := chunk["id"].(string); id != "" && s.ID == "" {
		s.ID = id
	}
	if m, _ := chunk["model"].(string); m != "" && s.Model == "" {
		s.Model = m
	}
	if u, ok := chunk["usage"].(map[string]any); ok && len(u) > 0 {
		s.usage = u
	}
	choices, _ := chunk["choices"].([]any)
	if len(choices) == 0 {
		return nil
	}
	ch, _ := choices[0].(map[string]any)
	if fr, _ := ch["finish_reason"].(string); fr != "" {
		s.finish = fr
	}
	delta, _ := ch["delta"].(map[string]any)
	if delta == nil {
		return nil
	}
	var parts []any
	for _, key := range []string{"reasoning_content", "reasoning"} {
		if r, _ := delta[key].(string); r != "" {
			parts = append(parts, map[string]any{"text": r, "thought": true})
			break
		}
	}
	if text, _ := delta["content"].(string); text != "" {
		parts = append(parts, map[string]any{"text": text})
	}
	if tcs, ok := delta["tool_calls"].([]any); ok {
		for i, raw := range tcs {
			tc, _ := raw.(map[string]any)
			if tc == nil {
				continue
			}
			idx := i
			if v, ok := asInt(tc["index"]); ok {
				idx = v
			}
			st := s.tools[idx]
			if st == nil {
				st = &geminiPendingToolCall{}
				s.tools[idx] = st
			}
			if id, _ := tc["id"].(string); id != "" {
				st.id = id
			}
			if sig := chatToolCallSignature(tc); sig != "" {
				st.signature = sig
			}
			if fn, ok := tc["function"].(map[string]any); ok {
				if name, _ := fn["name"].(string); name != "" {
					st.name = name
				}
				if args, _ := fn["arguments"].(string); args != "" {
					st.args.WriteString(args)
				}
			}
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return [][]byte{s.frame(parts, "")}
}

// Close 输出带 finishReason / usageMetadata 的末块（仅一次）。
func (s *ChatToGeminiStream) Close() [][]byte {
	if s == nil || s.done {
		return nil
	}
	s.done = true
	indexes := make([]int, 0, len(s.tools))
	for idx := range s.tools {
		indexes = append(indexes, idx)
	}
	sort.Ints(indexes)
	var parts []any
	for _, idx := range indexes {
		st := s.tools[idx]
		if st.name == "" {
			continue
		}
		call := map[string]any{"name": st.name, "args": parseToolArguments(st.args.String())}
		if st.id != "" {
			call["id"] = st.id
		}
		part := map[string]any{"functionCall": call}
		if st.signature != "" {
			part["thoughtSignature"] = st.signature
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		parts = []any{map[string]any{"text": ""}}
	}
	return [][]byte{s.frame(parts, openAIFinishToGemini(s.finish))}
}

func (s *ChatToGeminiStream) frame(parts []any, finish string) []byte {
	cand := map[string]any{
		"content": map[string]any{"role": "model", "parts": parts},
		"index":   0,
	}
	chunk := map[string]any{
		"candidates":   []any{cand},
		"modelVersion": s.Model,
	}
	if s.ID != "" {
		chunk["responseId"] = s.ID
	}
	if finish != "" {
		cand["finishReason"] = finish
		if s.usage != nil {
			chunk["usageMetadata"] = openAIUsageToGemini(s.usage)
		}
	}
	return geminiSSEFrame(chunk)
}

// ChatSSEToGeminiSSE 整包 Chat SSE → Gemini SSE（缓冲兜底路径）。
func ChatSSEToGeminiSSE(sse []byte, model string) []byte {
	conv := NewChatToGeminiStream(model)
	var frames [][]byte
	for _, ev := range parseSSEEvents(string(sse)) {
		frames = append(frames, conv.FeedData(ev.Data)...)
	}
	frames = append(frames, conv.Close()...)
	return JoinSSEFrames(frames)
}

// ---------- Gemini → Chat ----------

// GeminiToOpenAIStream 将 Gemini chunk 增量转为 chat.completion.chunk。
// thought 文本 → reasoning_content；functionCall（Gemini 流里是完整的）→ 一次性 tool_calls delta，签名放 extra_content；
// finishReason 与 usage 在 Close 时以末块输出，随后 [DONE]。
type GeminiToOpenAIStream struct {
	Model string
	ID    string

	roleSent bool
	finish   string
	finished bool
	hasTool  bool
	nextTool int
	usage    map[string]any
	done     bool
}

func NewGeminiToOpenAIStream(model string) *GeminiToOpenAIStream {
	return &GeminiToOpenAIStream{Model: model, ID: generateResponsesStreamID("chatcmpl-")}
}

// Finished 上游是否已给出 finishReason。
func (s *GeminiToOpenAIStream) Finished() bool { return s != nil && s.finished }

// Feed 处理一个 Gemini SSE data 载荷。
func (s *GeminiToOpenAIStream) Feed(data string) [][]byte {
	if s == nil || s.done {
		return nil
	}
	data = strings.TrimSpace(data)
	if data == "" || data == "[DONE]" {
		return nil
	}
	var chunk map[string]any
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return nil
	}
	if _, isErr := chunk["error"]; isErr {
		return nil
	}
	if id, _ := chunk["responseId"].(string); id != "" {
		s.ID = id
	}
	if mv, _ := chunk["modelVersion"].(string); mv != "" && s.Model == "" {
		s.Model = mv
	}
	if um, ok := chunk["usageMetadata"].(map[string]any); ok && len(um) > 0 {
		s.usage = um
	}
	cands, _ := chunk["candidates"].([]any)
	if len(cands) == 0 {
		return nil
	}
	cand, _ := cands[0].(map[string]any)
	if fr, _ := cand["finishReason"].(string); fr != "" {
		s.finish = fr
		s.finished = true
	}
	content, _ := cand["content"].(map[string]any)
	parts, _ := content["parts"].([]any)
	delta := map[string]any{}
	var text, reasoning strings.Builder
	var toolCalls, images []any
	for _, raw := range parts {
		pm, _ := raw.(map[string]any)
		if pm == nil {
			continue
		}
		if t, ok := pm["text"].(string); ok && t != "" {
			if geminiPartIsThought(pm) {
				reasoning.WriteString(t)
			} else {
				text.WriteString(t)
			}
		}
		if fc := geminiObject(pm, "functionCall", "function_call"); fc != nil {
			toolCalls = append(toolCalls, geminiFunctionCallToChat(fc, pm, s.nextTool))
			s.nextTool++
			s.hasTool = true
		}
		if image := geminiInlineImageToChat(pm); image != nil {
			images = append(images, image)
		}
	}
	if reasoning.Len() > 0 {
		delta["reasoning_content"] = reasoning.String()
	}
	if text.Len() > 0 {
		delta["content"] = text.String()
	}
	if len(toolCalls) > 0 {
		delta["tool_calls"] = toolCalls
	}
	if len(images) > 0 {
		delta["images"] = images
	}
	frames := s.ensureRole()
	if len(delta) > 0 {
		frames = append(frames, openAISSEFrame(openaiChunk(s.ID, s.Model, delta, nil)))
	}
	return frames
}

func (s *GeminiToOpenAIStream) ensureRole() [][]byte {
	if s.roleSent {
		return nil
	}
	s.roleSent = true
	return [][]byte{openAISSEFrame(openaiChunk(s.ID, s.Model, map[string]any{"role": "assistant", "content": ""}, nil))}
}

// Close 输出 finish_reason + usage 末块与 [DONE]（仅一次）。
func (s *GeminiToOpenAIStream) Close() [][]byte {
	if s == nil || s.done {
		return nil
	}
	s.done = true
	frames := s.ensureRole()
	chunk := map[string]any{
		"id":      s.ID,
		"object":  "chat.completion.chunk",
		"created": 0,
		"model":   s.Model,
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{},
			"finish_reason": geminiFinishToOpenAI(s.finish, s.hasTool),
		}},
	}
	if s.usage != nil {
		chunk["usage"] = geminiUsageToOpenAI(s.usage)
	}
	raw, _ := json.Marshal(chunk)
	frames = append(frames, openAISSEFrame(raw), []byte("data: [DONE]\n\n"))
	return frames
}

// GeminiSSEToOpenAISSE 整包 Gemini SSE → Chat SSE（缓冲兜底路径）。
func GeminiSSEToOpenAISSE(sse []byte, model string) []byte {
	conv := NewGeminiToOpenAIStream(model)
	var frames [][]byte
	for _, ev := range parseSSEEvents(string(sse)) {
		frames = append(frames, conv.Feed(ev.Data)...)
	}
	frames = append(frames, conv.Close()...)
	return JoinSSEFrames(frames)
}
