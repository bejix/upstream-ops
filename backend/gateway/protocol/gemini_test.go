package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func mustMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	return m
}

func dig(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			a, _ := v.([]any)
			if k >= len(a) {
				return nil
			}
			v = a[k]
		}
	}
	return v
}

func TestGeminiToOpenAIRequest_Full(t *testing.T) {
	body := `{
		"model":"gemini-2.5-flash","stream":true,
		"systemInstruction":{"parts":[{"text":"be brief"}]},
		"contents":[
			{"role":"user","parts":[
				{"text":"look"},
				{"inlineData":{"mimeType":"image/png","data":"AAAA"}},
				{"inlineData":{"mimeType":"audio/mpeg","data":"BBBB"}},
				{"inlineData":{"mimeType":"application/pdf","data":"CCCC"}},
				{"fileData":{"mimeType":"image/jpeg","fileUri":"https://x/a.jpg"}}
			]},
			{"role":"model","parts":[
				{"text":"thinking...","thought":true},
				{"functionCall":{"name":"get_weather","args":{"city":"SF"}},"thoughtSignature":"sig-1"}
			]},
			{"role":"user","parts":[
				{"functionResponse":{"name":"get_weather","response":{"result":"sunny"}}},
				{"text":"thanks"}
			]}
		],
		"generationConfig":{
			"temperature":0.3,"topP":0.9,"maxOutputTokens":256,"stopSequences":["END"],
			"responseMimeType":"application/json",
			"responseSchema":{"type":"OBJECT","properties":{"a":{"type":"STRING","nullable":true}},"propertyOrdering":["a"]},
			"thinkingConfig":{"thinkingBudget":16384,"includeThoughts":true}
		},
		"tools":[{"functionDeclarations":[
			{"name":"get_weather","description":"w","parameters":{"type":"OBJECT","properties":{"city":{"type":"STRING"}},"required":["city"]}},
			{"name":"other","parametersJsonSchema":{"type":"object","properties":{}}}
		]},{"googleSearch":{}}],
		"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["get_weather"]}}
	}`
	out, err := GeminiToOpenAIRequest([]byte(body), "", true)
	if err != nil {
		t.Fatal(err)
	}
	m := mustMap(t, out)
	if m["model"] != "gemini-2.5-flash" || m["stream"] != true {
		t.Fatalf("model/stream: %s", out)
	}
	if m["temperature"] != 0.3 || m["top_p"] != 0.9 || m["max_tokens"] != float64(256) {
		t.Fatalf("sampling: %s", out)
	}
	if dig(m, "stop", 0) != "END" {
		t.Fatalf("stop: %s", out)
	}
	if m["reasoning_effort"] != "high" {
		t.Fatalf("thinkingBudget 16384 → high, got %v", m["reasoning_effort"])
	}
	if dig(m, "response_format", "type") != "json_schema" ||
		dig(m, "response_format", "json_schema", "schema", "type") != "object" ||
		dig(m, "response_format", "json_schema", "schema", "properties", "a", "type", 1) != "null" ||
		dig(m, "response_format", "json_schema", "schema", "propertyOrdering") != nil {
		t.Fatalf("response schema: %s", out)
	}
	// ANY + 单个函数 → 指定函数；googleSearch 丢弃
	if dig(m, "tool_choice", "function", "name") != "get_weather" {
		t.Fatalf("tool_choice: %s", out)
	}
	tools, _ := m["tools"].([]any)
	if len(tools) != 2 || dig(tools, 0, "function", "parameters", "properties", "city", "type") != "string" {
		t.Fatalf("tools: %s", out)
	}

	msgs, _ := m["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("want system,user,assistant,tool,user got %d: %s", len(msgs), out)
	}
	if dig(msgs, 0, "role") != "system" || dig(msgs, 0, "content") != "be brief" {
		t.Fatalf("system: %v", msgs[0])
	}
	user := dig(msgs, 1, "content").([]any)
	if dig(user, 1, "image_url", "url") != "data:image/png;base64,AAAA" ||
		dig(user, 2, "input_audio", "format") != "mp3" ||
		dig(user, 3, "file", "filename") != "file.pdf" ||
		dig(user, 4, "image_url", "url") != "https://x/a.jpg" {
		t.Fatalf("multimodal: %v", user)
	}
	if dig(msgs, 2, "content") != nil {
		t.Fatalf("thought parts must not be replayed: %v", msgs[2])
	}
	callID := dig(msgs, 2, "tool_calls", 0, "id")
	if dig(msgs, 2, "tool_calls", 0, "extra_content", "google", "thought_signature") != "sig-1" ||
		dig(msgs, 2, "tool_calls", 0, "function", "arguments") != `{"city":"SF"}` {
		t.Fatalf("tool call: %v", msgs[2])
	}
	if dig(msgs, 3, "role") != "tool" || dig(msgs, 3, "tool_call_id") != callID || dig(msgs, 3, "content") != "sunny" {
		t.Fatalf("tool response must follow call with same id: %v / %v", msgs[3], callID)
	}
	if dig(msgs, 4, "content") != "thanks" {
		t.Fatalf("trailing user text: %v", msgs[4])
	}
}

func TestGeminiToOpenAIRequest_ToolConfigModes(t *testing.T) {
	cases := map[string]any{
		`{"mode":"NONE"}`:      "none",
		`{"mode":"AUTO"}`:      "auto",
		`{"mode":"VALIDATED"}`: "auto",
		`{"mode":"ANY"}`:       "required",
	}
	for cfg, want := range cases {
		body := `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"tools":[{"functionDeclarations":[{"name":"a"},{"name":"b"}]}],"toolConfig":{"functionCallingConfig":` + cfg + `}}`
		out, err := GeminiToOpenAIRequest([]byte(body), "m", false)
		if err != nil {
			t.Fatal(err)
		}
		if got := mustMap(t, out)["tool_choice"]; got != want {
			t.Fatalf("%s → %v want %v", cfg, got, want)
		}
	}
	// ANY + 多个允许函数：required 且只保留允许的工具
	body := `{"contents":[{"parts":[{"text":"x"}]}],"tools":[{"functionDeclarations":[{"name":"a"},{"name":"b"},{"name":"c"}]}],"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["a","c"]}}}`
	out, _ := GeminiToOpenAIRequest([]byte(body), "m", false)
	m := mustMap(t, out)
	if m["tool_choice"] != "required" || len(m["tools"].([]any)) != 2 {
		t.Fatalf("allowlist: %s", out)
	}
}

func TestGeminiRequestIntent(t *testing.T) {
	cases := []struct {
		body string
		want ReasoningIntent
	}{
		{`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`, ReasoningIntent{Mode: ReasoningLevel, Level: "high"}},
		{`{"generationConfig":{"thinkingConfig":{"thinkingBudget":-1}}}`, ReasoningIntent{Mode: ReasoningAuto}},
		{`{"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}}`, ReasoningIntent{Mode: ReasoningNone}},
		{`{"generationConfig":{"thinkingConfig":{"thinkingBudget":2048}}}`, ReasoningIntent{Mode: ReasoningBudget, Budget: 2048}},
		{`{"generation_config":{"thinking_config":{"thinking_budget":512}}}`, ReasoningIntent{Mode: ReasoningBudget, Budget: 512}},
		{`{"generationConfig":{"thinkingConfig":{"includeThoughts":true}}}`, ReasoningIntent{}},
		{`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"THINKING_LEVEL_UNSPECIFIED","thinkingBudget":1024}}}`, ReasoningIntent{Mode: ReasoningBudget, Budget: 1024}},
		{`{}`, ReasoningIntent{}},
	}
	for _, tc := range cases {
		if got := GeminiRequestIntent(mustMap(t, []byte(tc.body))); got != tc.want {
			t.Fatalf("%s → %+v want %+v", tc.body, got, tc.want)
		}
	}
	if inc, set := GeminiIncludeThoughts(mustMap(t, []byte(`{"generationConfig":{"thinkingConfig":{"includeThoughts":true}}}`))); !inc || !set {
		t.Fatal("includeThoughts")
	}
	// 0 关闭不下发 none 给 OpenAI；-1 动态交给上游默认
	for _, b := range []string{`{"thinkingBudget":0}`, `{"thinkingBudget":-1}`} {
		out, _ := GeminiToOpenAIRequest([]byte(`{"contents":[],"generationConfig":{"thinkingConfig":`+b+`}}`), "m", false)
		if _, ok := mustMap(t, out)["reasoning_effort"]; ok {
			t.Fatalf("%s must not set reasoning_effort: %s", b, out)
		}
	}
}

func geminiThinking(t *testing.T, model string, intent ReasoningIntent, body string) map[string]any {
	t.Helper()
	out, err := ApplyReasoningIntentForModel(KindGemini, []byte(body), intent, model)
	if err != nil {
		t.Fatal(err)
	}
	tc, _ := dig(mustMap(t, out), "generationConfig", "thinkingConfig").(map[string]any)
	return tc
}

func TestApplyReasoningIntent_GeminiFamilies(t *testing.T) {
	level := func(l string) ReasoningIntent { return ReasoningIntent{Mode: ReasoningLevel, Level: l} }
	budget := func(b int) ReasoningIntent { return ReasoningIntent{Mode: ReasoningBudget, Budget: b} }
	none := ReasoningIntent{Mode: ReasoningNone}
	auto := ReasoningIntent{Mode: ReasoningAuto}
	cases := []struct {
		model  string
		intent ReasoningIntent
		key    string
		want   any
	}{
		// 2.5：只写 thinkingBudget，按系列 clamp
		{"gemini-2.5-flash", level("high"), "thinkingBudget", float64(24576)},
		{"gemini-2.5-flash", level("max"), "thinkingBudget", float64(24576)},
		{"models/gemini-2.5-pro", level("max"), "thinkingBudget", float64(32768)},
		{"gemini-2.5-flash", budget(5000), "thinkingBudget", float64(5000)},
		{"gemini-2.5-flash-lite", level("minimal"), "thinkingBudget", float64(512)},
		{"gemini-2.5-flash", none, "thinkingBudget", float64(0)},
		{"gemini-2.5-pro", none, "thinkingBudget", float64(128)},
		{"gemini-2.5-flash", auto, "thinkingBudget", float64(-1)},
		// 3.x：写 thinkingLevel；auto 仍是 thinkingBudget=-1
		{"gemini-3-pro-preview", level("high"), "thinkingLevel", "high"},
		{"gemini-3-pro-preview", level("minimal"), "thinkingLevel", "low"},
		{"gemini-3-pro-preview", level("medium"), "thinkingLevel", "high"},
		{"gemini-3-flash-preview", level("minimal"), "thinkingLevel", "minimal"},
		{"gemini-3-flash-preview", level("medium"), "thinkingLevel", "medium"},
		{"gemini-3.1-pro", budget(1000), "thinkingLevel", "low"},
		{"gemini-3-pro-preview", none, "thinkingLevel", "low"},
		{"gemini-3-pro-preview", auto, "thinkingBudget", float64(-1)},
		// 无版本号的别名按预算写
		{"gemini-flash-latest", level("low"), "thinkingBudget", float64(1024)},
	}
	for _, tc := range cases {
		tcfg := geminiThinking(t, tc.model, tc.intent, `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"LOW","thinkingBudget":7,"includeThoughts":true}}}`)
		if tcfg[tc.key] != tc.want {
			t.Fatalf("%s %+v: %s=%v want %v (%v)", tc.model, tc.intent, tc.key, tcfg[tc.key], tc.want, tcfg)
		}
		other := "thinkingLevel"
		if tc.key == "thinkingLevel" {
			other = "thinkingBudget"
		}
		if _, ok := tcfg[other]; ok {
			t.Fatalf("%s %+v: stale %s kept: %v", tc.model, tc.intent, other, tcfg)
		}
		// 关闭思考时不再要求返回思考摘要；其它情况保留客户端的 includeThoughts
		if _, ok := tcfg["includeThoughts"]; ok == (tc.intent.Mode == ReasoningNone) {
			t.Fatalf("%s %+v: includeThoughts handling wrong: %v", tc.model, tc.intent, tcfg)
		}
	}
	// 2.0 不支持 thinking：剥掉 thinkingConfig，其它 generationConfig 保留
	out, _ := ApplyReasoningIntentForModel(KindGemini, []byte(`{"generationConfig":{"temperature":1,"thinkingConfig":{"thinkingBudget":10}}}`), level("high"), "gemini-2.0-flash")
	if s := string(out); strings.Contains(s, "thinkingConfig") || !strings.Contains(s, "temperature") {
		t.Fatalf("2.0: %s", out)
	}
	// snake_case 已有配置原地改写，不新增 camelCase 重复字段
	out, _ = ApplyReasoningIntentForModel(KindGemini, []byte(`{"generation_config":{"thinking_config":{"thinking_budget":10}}}`), level("low"), "gemini-2.5-flash")
	if s := string(out); strings.Contains(s, "generationConfig") || strings.Contains(s, "thinking_budget") || !strings.Contains(s, `"thinkingBudget":1024`) {
		t.Fatalf("snake_case: %s", out)
	}
	// body.model 回退
	out, _ = ApplyReasoningIntent(KindGemini, []byte(`{"model":"gemini-3-pro"}`), level("low"))
	if !strings.Contains(string(out), `"thinkingLevel":"low"`) {
		t.Fatalf("model from body: %s", out)
	}
}

func TestOpenAIToGeminiRequest(t *testing.T) {
	body := `{
		"model":"gemini-3-pro-preview","stream":true,"temperature":0.5,"top_p":0.8,"max_tokens":100,"stop":"X","n":2,
		"reasoning_effort":"high",
		"response_format":{"type":"json_schema","json_schema":{"name":"r","schema":{"type":"object","additionalProperties":false}}},
		"messages":[
			{"role":"system","content":"sys1"},
			{"role":"developer","content":"sys2"},
			{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD"}},{"type":"image_url","image_url":{"url":"https://x/y.webp"}}]},
			{"role":"assistant","content":null,"tool_calls":[
				{"id":"call_a","type":"function","function":{"name":"f","arguments":"{\"q\":1}"}},
				{"id":"call_b","type":"function","function":{"name":"g","arguments":""}}
			]},
			{"role":"tool","tool_call_id":"call_a","content":"{\"ok\":true}"},
			{"role":"tool","tool_call_id":"call_b","content":"plain"},
			{"role":"user","content":"next"}
		],
		"tools":[{"type":"function","function":{"name":"f","description":"d","parameters":{"type":"object","properties":{"q":{"type":"integer"}}}}},{"type":"function","function":{"name":"g"}}],
		"tool_choice":"required",
		"parallel_tool_calls":false
	}`
	out, err := OpenAIToGeminiRequest([]byte(body), "gemini-3-pro-preview", true)
	if err != nil {
		t.Fatal(err)
	}
	m := mustMap(t, out)
	if _, ok := m["model"]; ok {
		t.Fatalf("gemini body must not carry model: %s", out)
	}
	if dig(m, "systemInstruction", "parts", 0, "text") != "sys1\n\nsys2" {
		t.Fatalf("system: %s", out)
	}
	gc := m["generationConfig"].(map[string]any)
	if gc["temperature"] != 0.5 || gc["topP"] != 0.8 || gc["maxOutputTokens"] != float64(100) ||
		dig(gc, "stopSequences", 0) != "X" || gc["candidateCount"] != float64(2) ||
		gc["responseMimeType"] != "application/json" || dig(gc, "responseJsonSchema", "additionalProperties") != false {
		t.Fatalf("generationConfig: %v", gc)
	}
	if dig(gc, "thinkingConfig", "thinkingLevel") != "high" || dig(gc, "thinkingConfig", "includeThoughts") != true {
		t.Fatalf("thinking for gemini-3: %v", gc)
	}
	contents := m["contents"].([]any)
	// 相邻 user 回合（两条 functionResponse + 后续文本）合并为一个
	if len(contents) != 3 {
		t.Fatalf("want user,model,user got %d: %s", len(contents), out)
	}
	if dig(contents, 0, "parts", 1, "inlineData", "mimeType") != "image/png" ||
		dig(contents, 0, "parts", 2, "fileData", "mimeType") != "image/webp" {
		t.Fatalf("user parts: %v", contents[0])
	}
	// Gemini 3：历史里缺签名的第一个 functionCall 补占位签名，第二个不补
	if dig(contents, 1, "parts", 0, "thoughtSignature") != GeminiSkipThoughtSignature ||
		dig(contents, 1, "parts", 1, "thoughtSignature") != nil ||
		dig(contents, 1, "parts", 0, "functionCall", "args", "q") != float64(1) {
		t.Fatalf("model parts: %v", contents[1])
	}
	// 两条 tool 消息合并到同一个 user 回合
	parts := dig(contents, 2, "parts").([]any)
	if len(parts) != 3 || dig(parts, 0, "functionResponse", "name") != "f" ||
		dig(parts, 0, "functionResponse", "response", "ok") != true ||
		dig(parts, 1, "functionResponse", "response", "result") != "plain" ||
		dig(parts, 1, "functionResponse", "id") != "call_b" {
		t.Fatalf("tool responses: %v", contents[2])
	}
	if dig(parts, 2, "text") != "next" {
		t.Fatalf("last user text: %v", contents[2])
	}
	if dig(m, "tools", 0, "functionDeclarations", 0, "parametersJsonSchema", "properties", "q", "type") != "integer" {
		t.Fatalf("tools: %s", out)
	}
	// parallel_tool_calls=false 不会把工具关掉
	if dig(m, "toolConfig", "functionCallingConfig", "mode") != "ANY" {
		t.Fatalf("tool choice: %s", out)
	}

	// 2.5：thinkingBudget；缺签名不补占位
	out, _ = OpenAIToGeminiRequest([]byte(body), "gemini-2.5-flash", true)
	m = mustMap(t, out)
	if dig(m, "generationConfig", "thinkingConfig", "thinkingBudget") != float64(24576) {
		t.Fatalf("2.5 thinking: %s", out)
	}
	if strings.Contains(string(out), GeminiSkipThoughtSignature) {
		t.Fatalf("2.5 must not get placeholder signature: %s", out)
	}
}

func TestOpenAIToGeminiResponse(t *testing.T) {
	body := `{"id":"chatcmpl-1","model":"m","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant",
		"reasoning_content":"think","content":"answer",
		"tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{\"a\":1}"},"extra_content":{"google":{"thought_signature":"sig-x"}}}]}}],
		"usage":{"prompt_tokens":100,"completion_tokens":30,"total_tokens":130,"prompt_tokens_details":{"cached_tokens":40},"completion_tokens_details":{"reasoning_tokens":10}}}`
	out, err := OpenAIToGeminiResponse([]byte(body), "gemini-x")
	if err != nil {
		t.Fatal(err)
	}
	m := mustMap(t, out)
	parts := dig(m, "candidates", 0, "content", "parts").([]any)
	if dig(parts, 0, "thought") != true || dig(parts, 0, "text") != "think" || dig(parts, 1, "text") != "answer" {
		t.Fatalf("text parts: %v", parts)
	}
	if dig(parts, 2, "functionCall", "name") != "f" || dig(parts, 2, "functionCall", "args", "a") != float64(1) ||
		dig(parts, 2, "functionCall", "id") != "call_1" || dig(parts, 2, "thoughtSignature") != "sig-x" {
		t.Fatalf("function call part: %v", parts[2])
	}
	if dig(m, "candidates", 0, "finishReason") != "STOP" || dig(m, "candidates", 0, "content", "role") != "model" {
		t.Fatalf("finish/role: %s", out)
	}
	um := m["usageMetadata"].(map[string]any)
	// promptTokenCount 含缓存；candidates 不含思考
	if um["promptTokenCount"] != float64(100) || um["cachedContentTokenCount"] != float64(40) ||
		um["candidatesTokenCount"] != float64(20) || um["thoughtsTokenCount"] != float64(10) || um["totalTokenCount"] != float64(130) {
		t.Fatalf("usage: %v", um)
	}
	if m["modelVersion"] != "gemini-x" || m["responseId"] != "chatcmpl-1" {
		t.Fatalf("meta: %s", out)
	}
	for fr, want := range map[string]string{"stop": "STOP", "length": "MAX_TOKENS", "content_filter": "SAFETY", "": "STOP", "weird": "OTHER"} {
		if got := openAIFinishToGemini(fr); got != want {
			t.Fatalf("finish %q → %s want %s", fr, got, want)
		}
	}
}

func TestGeminiToOpenAIResponse(t *testing.T) {
	body := `{"responseId":"r1","modelVersion":"gemini-2.5-pro","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[
		{"text":"plan","thought":true},{"text":"Hi"},
		{"functionCall":{"name":"f","args":{"x":1}},"thoughtSignature":"sig-9"},
		{"inlineData":{"mimeType":"image/png","data":"Zm9v"}}]}}],
		"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":400,"candidatesTokenCount":50,"thoughtsTokenCount":20,"totalTokenCount":1070}}`
	out, err := GeminiToOpenAIResponse([]byte(body), "")
	if err != nil {
		t.Fatal(err)
	}
	m := mustMap(t, out)
	msg := dig(m, "choices", 0, "message").(map[string]any)
	if msg["content"] != "Hi" || msg["reasoning_content"] != "plan" || dig(msg, "images", 0, "image_url", "url") != "data:image/png;base64,Zm9v" {
		t.Fatalf("message: %v", msg)
	}
	if dig(msg, "tool_calls", 0, "extra_content", "google", "thought_signature") != "sig-9" ||
		!strings.HasPrefix(dig(msg, "tool_calls", 0, "id").(string), "call_") {
		t.Fatalf("tool call: %v", msg)
	}
	if dig(m, "choices", 0, "finish_reason") != "tool_calls" || m["model"] != "gemini-2.5-pro" || m["id"] != "r1" {
		t.Fatalf("finish/meta: %s", out)
	}
	u := m["usage"].(map[string]any)
	if u["prompt_tokens"] != float64(1000) || u["completion_tokens"] != float64(70) ||
		dig(u, "prompt_tokens_details", "cached_tokens") != float64(400) || dig(u, "completion_tokens_details", "reasoning_tokens") != float64(20) {
		t.Fatalf("usage: %v", u)
	}
	for reason, want := range map[string]string{"MAX_TOKENS": "length", "SAFETY": "content_filter", "RECITATION": "content_filter", "STOP": "stop", "": "stop"} {
		if got := geminiFinishToOpenAI(reason, false); got != want {
			t.Fatalf("finish %q → %s want %s", reason, got, want)
		}
	}
	// 被 promptFeedback 拦截：无候选 → content_filter
	out, _ = GeminiToOpenAIResponse([]byte(`{"promptFeedback":{"blockReason":"SAFETY"}}`), "m")
	if dig(mustMap(t, out), "choices", 0, "finish_reason") != "content_filter" {
		t.Fatalf("blocked: %s", out)
	}
}

func TestThoughtSignatureRoundTrip(t *testing.T) {
	// Gemini 上游 → Chat 客户端 → 下一轮回到 Gemini 上游：签名原样回传
	up := `{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"functionCall":{"name":"f","args":{}},"thoughtSignature":"SIG-UP"}]}}]}`
	chat, err := GeminiToOpenAIResponse([]byte(up), "gemini-3-pro-preview")
	if err != nil {
		t.Fatal(err)
	}
	msg := dig(mustMap(t, chat), "choices", 0, "message")
	next, _ := json.Marshal(map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "go"},
		msg,
		map[string]any{"role": "tool", "tool_call_id": dig(msg, "tool_calls", 0, "id"), "content": "done"},
	}})
	gem, err := OpenAIToGeminiRequest(next, "gemini-3-pro-preview", false)
	if err != nil {
		t.Fatal(err)
	}
	gm := mustMap(t, gem)
	if dig(gm, "contents", 1, "parts", 0, "thoughtSignature") != "SIG-UP" {
		t.Fatalf("signature lost going upstream: %s", gem)
	}
	if dig(gm, "contents", 2, "parts", 0, "functionResponse", "name") != "f" {
		t.Fatalf("function response name: %s", gem)
	}

	// Gemini 客户端 → Chat 上游 → 回 Gemini 客户端 → 下一轮请求：签名经 extra_content 携带
	chatResp := `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"},"extra_content":{"google":{"thought_signature":"SIG-DOWN"}}}]}}]}`
	gemResp, _ := OpenAIToGeminiResponse([]byte(chatResp), "m")
	part := dig(mustMap(t, gemResp), "candidates", 0, "content", "parts", 0)
	clientReq, _ := json.Marshal(map[string]any{"contents": []any{
		map[string]any{"role": "user", "parts": []any{map[string]any{"text": "go"}}},
		map[string]any{"role": "model", "parts": []any{part}},
		map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "c1", "name": "f", "response": map[string]any{"result": "ok"}}}}},
	}})
	chatReq, _ := GeminiToOpenAIRequest(clientReq, "m", false)
	cm := mustMap(t, chatReq)
	if dig(cm, "messages", 1, "tool_calls", 0, "extra_content", "google", "thought_signature") != "SIG-DOWN" ||
		dig(cm, "messages", 1, "tool_calls", 0, "id") != "c1" || dig(cm, "messages", 2, "tool_call_id") != "c1" {
		t.Fatalf("signature lost coming back: %s", chatReq)
	}

	// 流式：Gemini chunk → Chat delta 带签名；Chat delta → Gemini 末块带签名
	g2c := NewGeminiToOpenAIStream("m")
	frames := g2c.Feed(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f","args":{"k":"v"}},"thoughtSignature":"SIG-S"}]},"finishReason":"STOP"}]}`)
	frames = append(frames, g2c.Close()...)
	c2g := NewChatToGeminiStream("m")
	var out [][]byte
	for _, d := range ChatSSEDataPayloads(frames) {
		out = append(out, c2g.FeedData(d)...)
	}
	out = append(out, c2g.Close()...)
	joined := string(JoinSSEFrames(out))
	if !strings.Contains(joined, `"thoughtSignature":"SIG-S"`) || !strings.Contains(joined, `"args":{"k":"v"}`) {
		t.Fatalf("stream signature lost: %s", joined)
	}
}

func TestChatToGeminiStream(t *testing.T) {
	s := NewChatToGeminiStream("gemini-x")
	var frames [][]byte
	for _, d := range []string{
		`{"id":"c1","choices":[{"delta":{"role":"assistant","content":""}}]}`,
		`{"id":"c1","choices":[{"delta":{"reasoning_content":"hmm"}}]}`,
		`{"id":"c1","choices":[{"delta":{"content":"Hel"}}]}`,
		`{"id":"c1","choices":[{"delta":{"content":"lo"}}]}`,
		`{"id":"c1","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"f","arguments":"{\"a\""}}]}}]}`,
		`{"id":"c1","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":":2}"}}]}}]}`,
		`{"id":"c1","choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"id":"c1","choices":[],"usage":{"prompt_tokens":9,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":3}}}`,
		`[DONE]`,
	} {
		frames = append(frames, s.FeedData(d)...)
	}
	if len(frames) != 3 {
		t.Fatalf("want thought + 2 text chunks, got %d: %s", len(frames), JoinSSEFrames(frames))
	}
	for _, f := range frames {
		if GeminiFrameIsTerminal(f) {
			t.Fatalf("intermediate frame must not be terminal: %s", f)
		}
	}
	if !strings.Contains(string(frames[0]), `"thought":true`) || !strings.Contains(string(frames[1]), `"text":"Hel"`) {
		t.Fatalf("frames: %s", JoinSSEFrames(frames))
	}
	last := s.Close()
	if len(last) != 1 || !GeminiFrameIsTerminal(last[0]) {
		t.Fatalf("close: %s", JoinSSEFrames(last))
	}
	chunk := mustMap(t, []byte(strings.TrimSpace(strings.TrimPrefix(string(last[0]), "data: "))))
	if dig(chunk, "candidates", 0, "content", "parts", 0, "functionCall", "args", "a") != float64(2) ||
		dig(chunk, "candidates", 0, "finishReason") != "STOP" ||
		dig(chunk, "usageMetadata", "promptTokenCount") != float64(9) ||
		dig(chunk, "usageMetadata", "cachedContentTokenCount") != float64(3) ||
		chunk["responseId"] != "c1" || chunk["modelVersion"] != "gemini-x" {
		t.Fatalf("final chunk: %v", chunk)
	}
	if s.Close() != nil {
		t.Fatal("close must be idempotent")
	}
}

func TestGeminiToOpenAIStream(t *testing.T) {
	s := NewGeminiToOpenAIStream("m")
	var frames [][]byte
	frames = append(frames, s.Feed(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ponder","thought":true}]}}],"usageMetadata":{"promptTokenCount":5}}`)...)
	frames = append(frames, s.Feed(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Hi"}]}}]}`)...)
	if s.Finished() {
		t.Fatal("not finished yet")
	}
	frames = append(frames, s.Feed(`{"candidates":[{"content":{"role":"model","parts":[{"text":"!"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3,"thoughtsTokenCount":2,"totalTokenCount":10}}`)...)
	if !s.Finished() {
		t.Fatal("finishReason seen")
	}
	frames = append(frames, s.Close()...)
	out := string(JoinSSEFrames(frames))
	for _, want := range []string{`"role":"assistant"`, `"reasoning_content":"ponder"`, `"content":"Hi"`, `"finish_reason":"length"`, `"completion_tokens":5`, "data: [DONE]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
	if strings.Count(out, `"role":"assistant"`) != 1 {
		t.Fatalf("role sent once: %s", out)
	}
}

func TestGeminiErrorBodies(t *testing.T) {
	out := OpenAIErrorToGemini([]byte(`{"error":{"message":"slow down","type":"rate_limit_error"}}`), 429)
	m := mustMap(t, out)
	if dig(m, "error", "code") != float64(429) || dig(m, "error", "status") != "RESOURCE_EXHAUSTED" || dig(m, "error", "message") != "slow down" {
		t.Fatalf("openai → gemini: %s", out)
	}
	out = OpenAIErrorToGemini([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`), 529)
	if dig(mustMap(t, out), "error", "status") != "INTERNAL" || dig(mustMap(t, out), "error", "message") != "busy" {
		t.Fatalf("anthropic → gemini: %s", out)
	}
	native := `{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT"}}`
	if got := string(OpenAIErrorToGemini([]byte(native), 400)); got != native {
		t.Fatalf("gemini error must pass through: %s", got)
	}
	out = OpenAIErrorToGemini([]byte("upstream exploded"), 502)
	if dig(mustMap(t, out), "error", "message") != "upstream exploded" || dig(mustMap(t, out), "error", "status") != "UNAVAILABLE" {
		t.Fatalf("plain text: %s", out)
	}
	oa, err := GeminiErrorToOpenAI([]byte(native))
	if err != nil || dig(mustMap(t, oa), "error", "type") != "invalid_request_error" || dig(mustMap(t, oa), "error", "code") != "INVALID_ARGUMENT" {
		t.Fatalf("gemini → openai: %s %v", oa, err)
	}
	if msg, ok := GeminiChunkError(native); !ok || msg != "bad" {
		t.Fatalf("chunk error: %q %v", msg, ok)
	}
}

func TestGeminiKindAndPaths(t *testing.T) {
	if NormalizeKind("gemini") != KindGemini || NormalizeKind("GEMINI") != KindGemini {
		t.Fatal("normalize")
	}
	if got := ResolveUpstream("auto", KindGemini, "gemini-2.5-flash"); got != KindOpenAIChat {
		t.Fatalf("auto must not pick gemini for gemini inbound: %s", got)
	}
	if got := ResolveUpstream("auto", KindOpenAIChat, "gemini-2.5-flash"); got != KindOpenAIChat {
		t.Fatalf("auto must not pick gemini by model name: %s", got)
	}
	if got := ResolveUpstream("auto", KindGemini, "claude-sonnet-4-5"); got != KindAnthropic {
		t.Fatalf("claude heuristic: %s", got)
	}
	if got := ResolveUpstream("gemini", KindAnthropic, "x"); got != KindGemini {
		t.Fatalf("explicit gemini: %s", got)
	}
	if got := UpstreamPath(KindGemini, "/v1/chat/completions", "models/gemini-2.5-pro", false); got != "/v1beta/models/gemini-2.5-pro:generateContent" {
		t.Fatalf("non-stream path: %s", got)
	}
	if got := UpstreamPath(KindGemini, "/v1/messages", "gemini-2.5-pro", true); got != "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse" {
		t.Fatalf("stream path: %s", got)
	}
	if got := UpstreamPath(KindOpenAIChat, "/v1beta/models/x:generateContent", "x", true); got != "/v1/chat/completions" {
		t.Fatalf("gemini inbound to chat path: %s", got)
	}
	if !SupportsIncrementalStream(KindGemini, KindAnthropic, true) || !SupportsIncrementalStream(KindOpenAIResponses, KindGemini, true) {
		t.Fatal("gemini pairs must be incremental")
	}
	if got := string(StripGeminiTransportFields([]byte(`{"model":"m","stream":true,"contents":[]}`))); got != `{"contents":[]}` {
		t.Fatalf("strip: %s", got)
	}
}

func TestConvertRequest_GeminiViaChat(t *testing.T) {
	gem := `{"model":"m","contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":20000,"thinkingConfig":{"thinkingBudget":3000}}}`
	// Gemini → Anthropic：精确预算直接来自 Gemini 意图
	out, converted, err := ConvertRequest(KindGemini, KindAnthropic, []byte(gem), "claude-x", false)
	if err != nil || !converted {
		t.Fatal(err)
	}
	if dig(mustMap(t, out), "thinking", "budget_tokens") != float64(3000) {
		t.Fatalf("anthropic budget: %s", out)
	}
	// thinkingBudget=0 → Anthropic 明确关闭
	off := strings.Replace(gem, `"thinkingBudget":3000`, `"thinkingBudget":0`, 1)
	out, _, _ = ConvertRequest(KindGemini, KindAnthropic, []byte(off), "claude-x", false)
	if dig(mustMap(t, out), "thinking", "type") != "disabled" {
		t.Fatalf("anthropic disabled: %s", out)
	}
	out, _, _ = ConvertRequest(KindGemini, KindOpenAIResponses, []byte(gem), "gpt-5", true)
	if dig(mustMap(t, out), "reasoning", "effort") != "medium" {
		t.Fatalf("responses effort: %s", out)
	}
	// Anthropic → Gemini：budget_tokens 精确写入
	anth := `{"model":"m","max_tokens":9000,"thinking":{"type":"enabled","budget_tokens":6000},"messages":[{"role":"user","content":"hi"}]}`
	out, _, err = ConvertRequest(KindAnthropic, KindGemini, []byte(anth), "gemini-2.5-flash", true)
	if err != nil {
		t.Fatal(err)
	}
	if dig(mustMap(t, out), "generationConfig", "thinkingConfig", "thinkingBudget") != float64(6000) {
		t.Fatalf("gemini budget: %s", out)
	}
	// Gemini ↔ Gemini：不转换
	if _, converted, _ := ConvertRequest(KindGemini, KindGemini, []byte(gem), "m", false); converted {
		t.Fatal("same protocol must not convert")
	}
}
