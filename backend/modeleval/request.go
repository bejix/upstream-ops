package modeleval

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/bejix/upstream-ops/backend/gateway/protocol"
)

// defaultMaxOutputTokens 用例未设置输出上限时的默认值（Anthropic 必填 max_tokens）。
const defaultMaxOutputTokens = 8192

func effectiveMaxTokens(p PromptSpec) int {
	if p.MaxOutputTokens > 0 {
		return p.MaxOutputTokens
	}
	return defaultMaxOutputTokens
}

// builtRequest 构造好的网关请求。
type builtRequest struct {
	Path string
	Kind protocol.Kind
	Body []byte
	// ExpectedEffort 按目标协议换算后预期在用量日志里看到的强度（空 = 不校验）。
	ExpectedEffort string
}

// buildRequest 按入站协议构造请求体，并用 protocol.ApplyReasoningIntent 写入推理强度。
func buildRequest(protocolName, model string, p PromptSpec, effort string) (*builtRequest, error) {
	path, kind, err := protocolRoute(protocolName)
	if err != nil {
		return nil, err
	}
	maxTokens := effectiveMaxTokens(p)
	body := map[string]any{"model": model, "stream": p.Stream}
	switch kind {
	case protocol.KindOpenAIChat:
		msgs := make([]map[string]any, 0, 2)
		if p.System != "" {
			msgs = append(msgs, map[string]any{"role": "system", "content": p.System})
		}
		msgs = append(msgs, map[string]any{"role": "user", "content": p.User})
		body["messages"] = msgs
		// 推理模型要求 max_completion_tokens；网关的 Chat→Anthropic / Responses 转换同样识别该字段
		body["max_completion_tokens"] = maxTokens
		if p.Stream {
			body["stream_options"] = map[string]any{"include_usage": true}
		}
	case protocol.KindOpenAIResponses:
		body["input"] = []map[string]any{{
			"role":    "user",
			"content": []map[string]any{{"type": "input_text", "text": p.User}},
		}}
		if p.System != "" {
			body["instructions"] = p.System
		}
		body["max_output_tokens"] = maxTokens
		body["store"] = false
	case protocol.KindAnthropic:
		body["messages"] = []map[string]any{{"role": "user", "content": p.User}}
		if p.System != "" {
			body["system"] = p.System
		}
		body["max_tokens"] = maxTokens
	}
	if p.Temperature != nil {
		body["temperature"] = *p.Temperature
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	out := &builtRequest{Path: path, Kind: kind, Body: raw}
	if effort == "" {
		return out, nil
	}
	intent := protocol.IntentFromLevel(effort)
	if !intent.IsSet() {
		return out, nil
	}
	if out.Body, err = protocol.ApplyReasoningIntent(kind, raw, intent); err != nil {
		return nil, err
	}
	out.ExpectedEffort = expectedEffortEcho(kind, intent, maxTokens)
	return out, nil
}

// expectedEffortEcho 写入请求体后的实际强度档位（与用量日志 reasoning_effort 对比）。
func expectedEffortEcho(kind protocol.Kind, intent protocol.ReasoningIntent, maxTokens int) string {
	switch kind {
	case protocol.KindAnthropic:
		if budget, ok := intent.AnthropicBudget(maxTokens); ok {
			return protocol.BudgetToLevel(budget)
		}
		if intent.Mode == protocol.ReasoningNone {
			return "none"
		}
		return ""
	default:
		return intent.OpenAIEffort()
	}
}

// compareEffort 对比请求强度与用量日志回读强度，返回 (是否不一致, 提示)。
func compareEffort(requested, expected, echo string) (bool, string) {
	if requested == "" {
		return false, ""
	}
	echoNorm := protocol.NormalizeReasoningLevel(echo)
	if echoNorm == "" {
		echoNorm = strings.ToLower(strings.TrimSpace(echo))
	}
	if echoNorm == "" {
		return false, "用量日志未记录推理强度，无法确认请求强度 " + requested + " 是否生效"
	}
	want := expected
	if want == "" {
		want = requested
	}
	if echoNorm != want {
		return true, "请求强度 " + requested + "（预期 " + want + "），用量日志回读为 " + echo
	}
	return false, ""
}

// parsedOutput 解析后的模型输出。
type parsedOutput struct {
	Text         string
	Reasoning    string
	FinishReason string
	ErrorMessage string
	// FirstContentOffset 流式响应中第一个含正文或推理增量的事件结束位置（字节），-1 表示没有。
	FirstContentOffset int
}

// parseResponse 按协议解析网关响应（流式 SSE 或 JSON）。
func parseResponse(kind protocol.Kind, body []byte) parsedOutput {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return parseJSONResponse(kind, trimmed)
	}
	return parseSSE(kind, body)
}

func parseJSONResponse(kind protocol.Kind, body []byte) parsedOutput {
	out := parsedOutput{FirstContentOffset: -1}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		out.ErrorMessage = "响应不是合法 JSON：" + err.Error()
		return out
	}
	if msg := errorMessageOf(obj); msg != "" {
		out.ErrorMessage = msg
		return out
	}
	switch kind {
	case protocol.KindOpenAIChat:
		if choices, ok := obj["choices"].([]any); ok && len(choices) > 0 {
			ch, _ := choices[0].(map[string]any)
			msg, _ := ch["message"].(map[string]any)
			out.Text = contentText(msg["content"])
			out.Reasoning = firstString(msg, "reasoning_content", "reasoning")
			out.FinishReason, _ = ch["finish_reason"].(string)
		}
	case protocol.KindOpenAIResponses:
		responsesOutput(obj, &out)
	case protocol.KindAnthropic:
		var text, reasoning strings.Builder
		blocks, _ := obj["content"].([]any)
		for _, b := range blocks {
			blk, _ := b.(map[string]any)
			switch blk["type"] {
			case "text":
				s, _ := blk["text"].(string)
				text.WriteString(s)
			case "thinking":
				s, _ := blk["thinking"].(string)
				reasoning.WriteString(s)
			}
		}
		out.Text, out.Reasoning = text.String(), reasoning.String()
		out.FinishReason, _ = obj["stop_reason"].(string)
	}
	return out
}

// responsesOutput 从 Responses 完整对象中提取正文、推理摘要与结束原因。
func responsesOutput(obj map[string]any, out *parsedOutput) {
	var text, reasoning strings.Builder
	items, _ := obj["output"].([]any)
	for _, it := range items {
		item, _ := it.(map[string]any)
		switch item["type"] {
		case "message":
			parts, _ := item["content"].([]any)
			for _, p := range parts {
				part, _ := p.(map[string]any)
				if part["type"] == "output_text" {
					s, _ := part["text"].(string)
					text.WriteString(s)
				}
			}
		case "reasoning":
			for _, field := range []string{"summary", "content"} {
				parts, _ := item[field].([]any)
				for _, p := range parts {
					part, _ := p.(map[string]any)
					s, _ := part["text"].(string)
					reasoning.WriteString(s)
				}
			}
		}
	}
	out.Text, out.Reasoning = text.String(), reasoning.String()
	if out.Text == "" {
		out.Text, _ = obj["output_text"].(string)
	}
	status, _ := obj["status"].(string)
	out.FinishReason = status
	if inc, ok := obj["incomplete_details"].(map[string]any); ok {
		if reason, _ := inc["reason"].(string); reason != "" {
			out.FinishReason = reason
		}
	}
	if status == "failed" && out.ErrorMessage == "" {
		out.ErrorMessage = errorMessageOf(obj)
		if out.ErrorMessage == "" {
			out.ErrorMessage = "response failed"
		}
	}
}

// parseSSE 逐行解析 SSE，累积正文与推理增量，记录第一个内容事件的位置。
func parseSSE(kind protocol.Kind, body []byte) parsedOutput {
	out := parsedOutput{FirstContentOffset: -1}
	var text, reasoning strings.Builder
	var completed map[string]any
	offset := 0
	for offset < len(body) {
		end := bytes.IndexByte(body[offset:], '\n')
		var line []byte
		next := len(body)
		if end >= 0 {
			line = body[offset : offset+end]
			next = offset + end + 1
		} else {
			line = body[offset:]
		}
		offset = next
		line = bytes.TrimRight(line, "\r")
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[len("data:"):])
		if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
			continue
		}
		var ev map[string]any
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		beforeT, beforeR := text.Len(), reasoning.Len()
		if msg := errorMessageOf(ev); msg != "" && ev["type"] != "response.failed" {
			out.ErrorMessage = msg
		} else if ev["type"] == "error" {
			if msg, _ := ev["message"].(string); msg != "" {
				out.ErrorMessage = msg
			}
		}
		switch kind {
		case protocol.KindOpenAIChat:
			choices, _ := ev["choices"].([]any)
			for _, c := range choices {
				ch, _ := c.(map[string]any)
				delta, _ := ch["delta"].(map[string]any)
				text.WriteString(contentText(delta["content"]))
				reasoning.WriteString(firstString(delta, "reasoning_content", "reasoning"))
				if fr, _ := ch["finish_reason"].(string); fr != "" {
					out.FinishReason = fr
				}
			}
		case protocol.KindOpenAIResponses:
			typ, _ := ev["type"].(string)
			switch typ {
			case "response.output_text.delta":
				s, _ := ev["delta"].(string)
				text.WriteString(s)
			case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
				s, _ := ev["delta"].(string)
				reasoning.WriteString(s)
			case "response.completed", "response.incomplete", "response.failed":
				completed, _ = ev["response"].(map[string]any)
			}
		case protocol.KindAnthropic:
			switch ev["type"] {
			case "content_block_delta":
				delta, _ := ev["delta"].(map[string]any)
				switch delta["type"] {
				case "text_delta":
					s, _ := delta["text"].(string)
					text.WriteString(s)
				case "thinking_delta":
					s, _ := delta["thinking"].(string)
					reasoning.WriteString(s)
				}
			case "message_delta":
				delta, _ := ev["delta"].(map[string]any)
				if sr, _ := delta["stop_reason"].(string); sr != "" {
					out.FinishReason = sr
				}
			}
		}
		if out.FirstContentOffset < 0 && (text.Len() > beforeT || reasoning.Len() > beforeR) {
			out.FirstContentOffset = offset
		}
	}
	out.Text, out.Reasoning = text.String(), reasoning.String()
	if completed != nil {
		// 增量缺失时用 completed 事件里的完整输出兜底；结束原因以 completed 为准
		full := parsedOutput{}
		responsesOutput(completed, &full)
		if out.Text == "" {
			out.Text = full.Text
		}
		if out.Reasoning == "" {
			out.Reasoning = full.Reasoning
		}
		out.FinishReason = full.FinishReason
		if full.ErrorMessage != "" {
			out.ErrorMessage = full.ErrorMessage
		}
	}
	return out
}

// errorMessageOf 提取 {"error":{"message":...}} / {"error":"..."} / {"type":"error",...}。
func errorMessageOf(obj map[string]any) string {
	switch e := obj["error"].(type) {
	case string:
		return e
	case map[string]any:
		if msg, _ := e["message"].(string); msg != "" {
			return msg
		}
		if typ, _ := e["type"].(string); typ != "" {
			return typ
		}
		return "upstream error"
	}
	return ""
}

// contentText Chat content 可能是字符串或 [{type:text,text}] 数组。
func contentText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var b strings.Builder
		for _, p := range c {
			part, _ := p.(map[string]any)
			if s, ok := part["text"].(string); ok {
				b.WriteString(s)
			}
		}
		return b.String()
	}
	return ""
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}
