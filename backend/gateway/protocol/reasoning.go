// 推理强度统一层：各协议的推理参数先归一成 ReasoningIntent，再按目标协议写回。
//
// 档位与预算换算表对齐 CLIProxyAPI internal/thinking/convert.go：
//
//	none 0 · auto -1 · minimal 512 · low 1024 · medium 8192 · high 24576 · xhigh 32768 · max 128000
package protocol

import (
	"encoding/json"
	"strconv"
	"strings"
)

// ReasoningMode 推理意图的类型。
type ReasoningMode uint8

const (
	// ReasoningUnset 请求未指定推理参数。
	ReasoningUnset ReasoningMode = iota
	// ReasoningNone 明确关闭推理。
	ReasoningNone
	// ReasoningAuto 由上游自行决定（动态预算）。
	ReasoningAuto
	// ReasoningBudget 数值预算（token）。
	ReasoningBudget
	// ReasoningLevel 档位（minimal / low / medium / high / xhigh / max）。
	ReasoningLevel
)

// ReasoningIntent 与协议无关的推理意图。
type ReasoningIntent struct {
	Mode   ReasoningMode
	Budget int
	Level  string
}

var reasoningLevelBudgets = map[string]int{
	"minimal": 512,
	"low":     1024,
	"medium":  8192,
	"high":    24576,
	"xhigh":   32768,
	"max":     128000,
}

// NormalizeReasoningLevel 归一档位名；不认识的返回空串。none / auto 也作为合法值返回。
func NormalizeReasoningLevel(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "none", "auto":
		return v
	case "extrahigh", "x-high":
		return "xhigh"
	}
	if _, ok := reasoningLevelBudgets[v]; ok {
		return v
	}
	return ""
}

// IntentFromLevel 由档位名构造意图；不认识的档位返回 Unset。
func IntentFromLevel(raw string) ReasoningIntent {
	switch level := NormalizeReasoningLevel(raw); level {
	case "":
		return ReasoningIntent{}
	case "none":
		return ReasoningIntent{Mode: ReasoningNone}
	case "auto":
		return ReasoningIntent{Mode: ReasoningAuto}
	default:
		return ReasoningIntent{Mode: ReasoningLevel, Level: level}
	}
}

// IntentFromBudget 由数值预算构造意图：0 关闭，-1 动态。
func IntentFromBudget(budget int) ReasoningIntent {
	switch {
	case budget == 0:
		return ReasoningIntent{Mode: ReasoningNone}
	case budget < 0:
		return ReasoningIntent{Mode: ReasoningAuto}
	default:
		return ReasoningIntent{Mode: ReasoningBudget, Budget: budget}
	}
}

// BudgetToLevel 预算反推档位（按换算表的区间上界）。
func BudgetToLevel(budget int) string {
	switch {
	case budget <= 0:
		return "none"
	case budget <= 512:
		return "minimal"
	case budget <= 1024:
		return "low"
	case budget <= 8192:
		return "medium"
	case budget <= 24576:
		return "high"
	case budget <= 32768:
		return "xhigh"
	default:
		return "max"
	}
}

// IsSet 请求是否带了推理意图。
func (i ReasoningIntent) IsSet() bool { return i.Mode != ReasoningUnset }

// Label 用量记录展示用的档位名（预算换算成档位）。
func (i ReasoningIntent) Label() string {
	switch i.Mode {
	case ReasoningNone:
		return "none"
	case ReasoningAuto:
		return "auto"
	case ReasoningBudget:
		return BudgetToLevel(i.Budget)
	case ReasoningLevel:
		return i.Level
	}
	return ""
}

// OpenAIEffort 换成 OpenAI reasoning_effort / reasoning.effort：
// OpenAI 没有 auto（返回空串，交给上游默认）；max 映射为 xhigh。
func (i ReasoningIntent) OpenAIEffort() string {
	switch i.Mode {
	case ReasoningNone:
		return "none"
	case ReasoningBudget, ReasoningLevel:
		if level := i.Label(); level == "max" {
			return "xhigh"
		} else {
			return level
		}
	}
	return ""
}

// anthropicMinThinkingBudget Anthropic budget_tokens 下限。
const anthropicMinThinkingBudget = 1024

// AnthropicBudget 换成 Anthropic thinking.budget_tokens：auto 按 high；
// 预算不低于 1024 且必须小于 max_tokens，放不下时不开启。
func (i ReasoningIntent) AnthropicBudget(maxTokens int) (int, bool) {
	var budget int
	switch i.Mode {
	case ReasoningUnset, ReasoningNone:
		return 0, false
	case ReasoningAuto:
		budget = reasoningLevelBudgets["high"]
	case ReasoningBudget:
		budget = i.Budget
	case ReasoningLevel:
		budget = reasoningLevelBudgets[i.Level]
	}
	if budget < anthropicMinThinkingBudget {
		budget = anthropicMinThinkingBudget
	}
	if budget >= maxTokens {
		budget = maxTokens - 1
	}
	if budget < anthropicMinThinkingBudget {
		return 0, false
	}
	return budget, true
}

// OpenAIChatRequestIntent 读取 Chat Completions 的 reasoning_effort。
func OpenAIChatRequestIntent(in map[string]any) ReasoningIntent {
	effort, _ := in["reasoning_effort"].(string)
	return IntentFromLevel(effort)
}

// ResponsesRequestIntent 读取 Responses 的 reasoning.effort。
func ResponsesRequestIntent(in map[string]any) ReasoningIntent {
	if r, ok := in["reasoning"].(map[string]any); ok {
		effort, _ := r["effort"].(string)
		return IntentFromLevel(effort)
	}
	return ReasoningIntent{}
}

// AnthropicRequestIntent 读取 Anthropic 请求：output_config.effort 优先；
// 其次 thinking.enabled 的 budget_tokens；thinking.adaptive 未给 effort 时按 Anthropic 默认的 high；
// thinking.disabled 为关闭。
func AnthropicRequestIntent(in map[string]any) ReasoningIntent {
	if oc, ok := in["output_config"].(map[string]any); ok {
		if e, ok := oc["effort"].(string); ok {
			if intent := IntentFromLevel(e); intent.IsSet() {
				return intent
			}
		}
	}
	thinking, ok := in["thinking"].(map[string]any)
	if !ok {
		return ReasoningIntent{}
	}
	switch typ, _ := thinking["type"].(string); typ {
	case "enabled":
		budget, _ := asInt(thinking["budget_tokens"])
		if budget <= 0 {
			return ReasoningIntent{Mode: ReasoningLevel, Level: "medium"}
		}
		return ReasoningIntent{Mode: ReasoningBudget, Budget: budget}
	case "adaptive":
		return ReasoningIntent{Mode: ReasoningLevel, Level: "high"}
	case "disabled":
		return ReasoningIntent{Mode: ReasoningNone}
	}
	return ReasoningIntent{}
}

// ParseReasoningSuffix 解析模型名后缀 model(value)：value 为档位（high）、none / auto、
// 或数字预算（16384；0 关闭，-1 动态）。无法识别时原样返回、意图为 Unset。
func ParseReasoningSuffix(model string) (string, ReasoningIntent) {
	trimmed := strings.TrimSpace(model)
	if !strings.HasSuffix(trimmed, ")") {
		return model, ReasoningIntent{}
	}
	open := strings.LastIndex(trimmed, "(")
	if open <= 0 {
		return model, ReasoningIntent{}
	}
	base := strings.TrimSpace(trimmed[:open])
	value := strings.TrimSpace(trimmed[open+1 : len(trimmed)-1])
	if base == "" || value == "" {
		return model, ReasoningIntent{}
	}
	if n, err := strconv.Atoi(value); err == nil {
		if n < -1 {
			return model, ReasoningIntent{}
		}
		return base, IntentFromBudget(n)
	}
	if intent := IntentFromLevel(value); intent.IsSet() {
		return base, intent
	}
	return model, ReasoningIntent{}
}

// ApplyReasoningIntent 用意图覆盖目标协议请求体里的推理参数（模型名后缀等高优先级来源）。
// 意图为 Unset 时原样返回。Gemini 需要按模型族选择写法，模型名取 body.model；
// body 里没有 model 时（Gemini 原生请求体）请用 ApplyReasoningIntentForModel。
func ApplyReasoningIntent(kind Kind, body []byte, intent ReasoningIntent) ([]byte, error) {
	return ApplyReasoningIntentForModel(kind, body, intent, "")
}

// ApplyReasoningIntentForModel 同 ApplyReasoningIntent，model 非空时用它判断 Gemini 模型族。
func ApplyReasoningIntentForModel(kind Kind, body []byte, intent ReasoningIntent, model string) ([]byte, error) {
	if !intent.IsSet() || len(body) == 0 {
		return body, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, err
	}
	switch NormalizeKind(kind) {
	case KindGemini:
		if model == "" {
			model, _ = obj["model"].(string)
		}
		applyGeminiThinking(obj, intent, model, false)
	case KindAnthropic:
		delete(obj, "thinking")
		if oc, ok := obj["output_config"].(map[string]any); ok {
			delete(oc, "effort")
			if len(oc) == 0 {
				delete(obj, "output_config")
			}
		}
		maxTokens, _ := asInt(obj["max_tokens"])
		if budget, ok := intent.AnthropicBudget(maxTokens); ok {
			obj["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
			deleteAnthropicSamplingForThinking(obj)
		} else if intent.Mode == ReasoningNone {
			obj["thinking"] = map[string]any{"type": "disabled"}
		}
	case KindOpenAIResponses:
		effort := intent.OpenAIEffort()
		r, _ := obj["reasoning"].(map[string]any)
		if effort == "" {
			if r != nil {
				delete(r, "effort")
			}
			break
		}
		if r == nil {
			r = map[string]any{}
			obj["reasoning"] = r
		}
		r["effort"] = effort
	case KindOpenAI, KindOpenAIChat:
		if effort := intent.OpenAIEffort(); effort != "" {
			obj["reasoning_effort"] = effort
		} else {
			delete(obj, "reasoning_effort")
		}
	default:
		return body, nil
	}
	return json.Marshal(obj)
}

// deleteAnthropicSamplingForThinking Anthropic 开启 thinking 时不接受自定义 temperature / top_p。
func deleteAnthropicSamplingForThinking(obj map[string]any) {
	delete(obj, "temperature")
	delete(obj, "top_p")
}

// ---------- Gemini thinkingConfig ----------

// geminiField 取 Gemini 字段（REST 同时接受 camelCase 与 snake_case），返回实际键名与值。
func geminiField(m map[string]any, keys ...string) (string, any) {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return k, v
		}
	}
	return "", nil
}

// geminiObject 取 Gemini 对象字段。
func geminiObject(m map[string]any, keys ...string) map[string]any {
	if m == nil {
		return nil
	}
	_, v := geminiField(m, keys...)
	obj, _ := v.(map[string]any)
	return obj
}

// geminiThinkingConfig 读取 generationConfig.thinkingConfig。
func geminiThinkingConfig(in map[string]any) map[string]any {
	return geminiObject(geminiObject(in, "generationConfig", "generation_config"), "thinkingConfig", "thinking_config")
}

// GeminiRequestIntent 读取 Gemini 请求的 generationConfig.thinkingConfig：
// thinkingLevel 优先（LOW / HIGH 等，大小写不敏感）；其次 thinkingBudget（-1 动态，0 关闭）。
// 只有 includeThoughts 时意图为 Unset（是否思考交给模型默认）。
func GeminiRequestIntent(in map[string]any) ReasoningIntent {
	tc := geminiThinkingConfig(in)
	if tc == nil {
		return ReasoningIntent{}
	}
	if _, v := geminiField(tc, "thinkingLevel", "thinking_level"); v != nil {
		if level, ok := v.(string); ok {
			if intent := IntentFromLevel(level); intent.IsSet() {
				return intent
			}
		}
	}
	if _, v := geminiField(tc, "thinkingBudget", "thinking_budget"); v != nil {
		if n, ok := asInt(v); ok && n >= -1 {
			return IntentFromBudget(n)
		}
	}
	return ReasoningIntent{}
}

// GeminiIncludeThoughts 读取 thinkingConfig.includeThoughts；set=false 表示请求未指定。
func GeminiIncludeThoughts(in map[string]any) (include, set bool) {
	tc := geminiThinkingConfig(in)
	if tc == nil {
		return false, false
	}
	_, v := geminiField(tc, "includeThoughts", "include_thoughts")
	b, ok := v.(bool)
	return b, ok
}

// geminiThinkingStyle Gemini 模型族的 thinking 写法。
type geminiThinkingStyle uint8

const (
	// geminiThinkingBudgetStyle 2.5 系列与无法识别版本的模型：只写 thinkingBudget。
	geminiThinkingBudgetStyle geminiThinkingStyle = iota
	// geminiThinkingLevelStyle 3.x 及以上：写 thinkingLevel（auto 仍写 thinkingBudget=-1）。
	geminiThinkingLevelStyle
	// geminiThinkingUnsupported 2.0 及更早：不支持 thinking，剥掉 thinkingConfig。
	geminiThinkingUnsupported
)

// geminiModelThinkingStyle 按模型名里的 gemini-<版本> 判断写法；没有版本号的别名（如 gemini-flash-latest）按预算写。
func geminiModelThinkingStyle(model string) geminiThinkingStyle {
	m := strings.ToLower(GeminiModelID(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	idx := strings.Index(m, "gemini-")
	if idx < 0 {
		return geminiThinkingBudgetStyle
	}
	rest := m[idx+len("gemini-"):]
	end := 0
	for end < len(rest) && (rest[end] == '.' || (rest[end] >= '0' && rest[end] <= '9')) {
		end++
	}
	version := strings.Trim(rest[:end], ".")
	if version == "" {
		return geminiThinkingBudgetStyle
	}
	majorRaw, minorRaw, _ := strings.Cut(version, ".")
	major, err := strconv.Atoi(majorRaw)
	if err != nil {
		return geminiThinkingBudgetStyle
	}
	minor := 0
	if minorRaw != "" {
		minorRaw, _, _ = strings.Cut(minorRaw, ".")
		minor, _ = strconv.Atoi(minorRaw)
	}
	switch {
	case major >= 3:
		return geminiThinkingLevelStyle
	case major == 2 && minor >= 5:
		return geminiThinkingBudgetStyle
	default:
		return geminiThinkingUnsupported
	}
}

// geminiBudgetRange 2.5 系列 thinkingBudget 的取值范围（Google 文档）：
// flash-lite 512–24576 可关闭；flash 1–24576 可关闭；pro 128–32768 不可关闭；其它只封顶 32768。
func geminiBudgetRange(model string) (minBudget, maxBudget int, canDisable bool) {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "flash-lite"):
		return 512, 24576, true
	case strings.Contains(m, "flash"):
		return 1, 24576, true
	case strings.Contains(m, "pro"):
		return 128, 32768, false
	}
	// 未知模型只按 Gemini 现有最大预算封顶
	return 0, 32768, true
}

// geminiThinkingLevel 把统一档位换成 Gemini 3 的 thinkingLevel。
// Flash 系支持 minimal / low / medium / high；其它（Pro）只有 low / high，minimal 归 low、medium 归 high。
func geminiThinkingLevel(level, model string) string {
	flash := strings.Contains(strings.ToLower(model), "flash")
	switch level {
	case "none", "minimal":
		if flash {
			return "minimal"
		}
		return "low"
	case "low":
		return "low"
	case "medium":
		if flash {
			return "medium"
		}
		return "high"
	default:
		return "high"
	}
}

// applyGeminiThinking 把意图写进 generationConfig.thinkingConfig（覆盖已有的 budget / level）。
// includeThoughts=true 时在开启思考的意图下同时打开 includeThoughts（跨协议转换用，让思考摘要回到客户端）。
func applyGeminiThinking(obj map[string]any, intent ReasoningIntent, model string, includeThoughts bool) {
	if !intent.IsSet() {
		return
	}
	gcKey, gcVal := geminiField(obj, "generationConfig", "generation_config")
	gc, _ := gcVal.(map[string]any)
	if gcKey == "" || gc == nil {
		gcKey, gc = "generationConfig", map[string]any{}
	}
	tcKey, tcVal := geminiField(gc, "thinkingConfig", "thinking_config")
	tc, _ := tcVal.(map[string]any)
	if tcKey == "" || tc == nil {
		tcKey, tc = "thinkingConfig", map[string]any{}
	}
	for _, k := range []string{"thinkingBudget", "thinking_budget", "thinkingLevel", "thinking_level"} {
		delete(tc, k)
	}

	style := geminiModelThinkingStyle(model)
	if style == geminiThinkingUnsupported {
		delete(gc, tcKey)
		if len(gc) > 0 {
			obj[gcKey] = gc
		}
		return
	}
	switch intent.Mode {
	case ReasoningAuto:
		tc["thinkingBudget"] = -1
	case ReasoningNone:
		if style == geminiThinkingLevelStyle {
			// Gemini 3 不能关闭思考，只能降到最低档
			tc["thinkingLevel"] = geminiThinkingLevel("none", model)
		} else if minBudget, _, canDisable := geminiBudgetRange(model); canDisable {
			tc["thinkingBudget"] = 0
		} else {
			tc["thinkingBudget"] = minBudget
		}
		delete(tc, "includeThoughts")
		delete(tc, "include_thoughts")
	case ReasoningBudget, ReasoningLevel:
		if style == geminiThinkingLevelStyle {
			tc["thinkingLevel"] = geminiThinkingLevel(intent.Label(), model)
			break
		}
		budget := intent.Budget
		if intent.Mode == ReasoningLevel {
			budget = reasoningLevelBudgets[intent.Level]
		}
		if minBudget, maxBudget, _ := geminiBudgetRange(model); maxBudget > 0 {
			if budget < minBudget {
				budget = minBudget
			}
			if budget > maxBudget {
				budget = maxBudget
			}
		}
		tc["thinkingBudget"] = budget
	}
	if includeThoughts && intent.Mode != ReasoningNone {
		if _, v := geminiField(tc, "includeThoughts", "include_thoughts"); v == nil {
			tc["includeThoughts"] = true
		}
	}
	gc[tcKey] = tc
	obj[gcKey] = gc
}
