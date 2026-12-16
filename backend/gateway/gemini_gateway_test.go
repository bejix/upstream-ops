package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/bejix/upstream-ops/backend/crypto"
	"github.com/bejix/upstream-ops/backend/gateway/protocol"
	"github.com/bejix/upstream-ops/backend/storage"
	"github.com/gin-gonic/gin"
)

func TestParseGeminiUsage_CacheNotDoubleCounted(t *testing.T) {
	body := []byte(`{"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":400,"candidatesTokenCount":50,"thoughtsTokenCount":20,"toolUsePromptTokenCount":5,"totalTokenCount":1075}}`)
	u := ParseUsage(body, false, protocol.KindGemini)
	if u.InputTokens != 1005 || u.CacheReadTokens != 400 || u.OutputTokens != 70 || u.ReasoningTokens != 20 {
		t.Fatalf("raw usage: %+v", u)
	}
	// 落库 / 计费前拆互斥桶：promptTokenCount 已含缓存，缓存只计一次
	split := SplitOpenAIUsageBuckets(u)
	if split.InputTokens != 605 || split.CacheReadTokens != 400 {
		t.Fatalf("split: %+v", split)
	}

	sse := []byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"a\"}]}}],\"usageMetadata\":{\"promptTokenCount\":1000}}\r\n\r\n" +
		"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"b\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":1000,\"cachedContentTokenCount\":400,\"candidatesTokenCount\":50,\"totalTokenCount\":1050}}\r\n\r\n")
	if u := ParseUsage(sse, true, protocol.KindGemini); u.InputTokens != 1000 || u.CacheReadTokens != 400 || u.OutputTokens != 50 {
		t.Fatalf("sse usage: %+v", u)
	}
	// 旁路收集的 data 逐行拼接（流式 finalize 兜底）与 JSON 数组形态
	lines := []byte(`{"usageMetadata":{"promptTokenCount":7}}` + "\n" + `{"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3}}` + "\n")
	if u := ParseUsage(lines, true, protocol.KindGemini); u.InputTokens != 7 || u.OutputTokens != 3 {
		t.Fatalf("line usage: %+v", u)
	}
	arr := []byte(`[{"usageMetadata":{"promptTokenCount":2}},{"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":9}}]`)
	if u := ParseUsage(arr, true, protocol.KindGemini); u.InputTokens != 2 || u.OutputTokens != 9 {
		t.Fatalf("array usage: %+v", u)
	}
	// 图片输出 token
	img := []byte(`{"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1300,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1290},{"modality":"TEXT","tokenCount":10}]}}`)
	if u := ParseGeminiUsage(img); u.ImageOutputTokens != 1290 {
		t.Fatalf("image usage: %+v", u)
	}
}

func TestBuildUpstreamHTTPRequest_GeminiAuth(t *testing.T) {
	rt := &Runtime{Service: &Service{}}
	cases := []struct {
		style      string
		wantGoog   string
		wantBearer string
	}{
		{storage.GatewayProviderAuthBoth, "sk-g", ""},
		{storage.GatewayProviderAuthXAPIKey, "sk-g", ""},
		{storage.GatewayProviderAuthBearer, "", "Bearer sk-g"},
	}
	for _, tc := range cases {
		target := &upstreamTarget{BaseURL: "https://up.example", APIKey: "sk-g", Provider: &storage.GatewayProvider{AuthStyle: tc.style}}
		in := http.Header{"Openai-Beta": []string{"x"}, "Authorization": []string{"Bearer client-key"}}
		req, err := rt.buildUpstreamHTTPRequest(context.Background(), target, "/v1beta/models/m:streamGenerateContent?alt=sse", http.MethodPost, in, []byte(`{}`), protocol.KindGemini, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := req.Header.Get("x-goog-api-key"); got != tc.wantGoog {
			t.Fatalf("%s: x-goog-api-key=%q", tc.style, got)
		}
		if got := req.Header.Get("Authorization"); got != tc.wantBearer {
			t.Fatalf("%s: Authorization=%q", tc.style, got)
		}
		if req.Header.Get("x-api-key") != "" || req.Header.Get("OpenAI-Beta") != "" {
			t.Fatalf("%s: foreign headers leaked: %v", tc.style, req.Header)
		}
		if req.URL.Path != "/v1beta/models/m:streamGenerateContent" || req.URL.Query().Get("alt") != "sse" {
			t.Fatalf("url: %s", req.URL)
		}
	}
}

func TestPrepareUpstreamRequest_GeminiPathAndBody(t *testing.T) {
	svc := (*Service)(nil)
	// Gemini 客户端 → Gemini 上游：不转换，只换模型路径并去掉注入字段
	body := `{"model":"alias","stream":false,"contents":[{"parts":[{"text":"x"}]}]}`
	fwd, path, converted, err := svc.prepareUpstreamRequest([]byte(body), protocol.KindGemini, protocol.KindGemini, "gemini-2.5-pro", false, "/v1beta/models/alias:generateContent")
	if err != nil || converted {
		t.Fatalf("converted=%v err=%v", converted, err)
	}
	if path != "/v1beta/models/gemini-2.5-pro:generateContent" {
		t.Fatalf("path=%s", path)
	}
	if strings.Contains(string(fwd), `"model"`) || strings.Contains(string(fwd), `"stream"`) {
		t.Fatalf("transport fields leaked: %s", fwd)
	}
	// Chat 客户端 → Gemini 上游（流式）
	fwd, path, converted, err = svc.prepareUpstreamRequest([]byte(`{"model":"x","stream":true,"messages":[{"role":"user","content":"hi"}]}`), protocol.KindOpenAIChat, protocol.KindGemini, "gemini-2.5-flash", true, "/v1/chat/completions")
	if err != nil || !converted || path != "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse" {
		t.Fatalf("path=%s converted=%v err=%v", path, converted, err)
	}
	if strings.Contains(string(fwd), `"stream_options"`) || strings.Contains(string(fwd), `"model"`) {
		t.Fatalf("chat-only fields leaked: %s", fwd)
	}
	// Responses 客户端（工具桥路径）→ Gemini 上游
	fwd, path, converted, _, err = svc.prepareUpstreamRequestWithToolBridge([]byte(`{"model":"x","input":"hi","tools":[{"type":"function","name":"f","parameters":{"type":"object"}}]}`), protocol.KindOpenAIResponses, protocol.KindGemini, "gemini-2.5-flash", false, "/v1/responses")
	if err != nil || !converted || path != "/v1beta/models/gemini-2.5-flash:generateContent" || !strings.Contains(string(fwd), "functionDeclarations") {
		t.Fatalf("responses bridge: path=%s fwd=%s err=%v", path, fwd, err)
	}
}

func TestForwardStream_GeminiEmptyAndIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name              string
		inbound, upstream protocolKind
		converted         bool
	}{
		{"gemini passthrough", protocol.KindGemini, protocol.KindGemini, false},
		{"chat to gemini", protocol.KindOpenAIChat, protocol.KindGemini, true},
		{"gemini to chat", protocol.KindGemini, protocol.KindOpenAIChat, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, rec := runEmptyStreamCase(t, ": PING\n\n", tc.inbound, tc.upstream, tc.converted)
			if res.Committed || rec.Body.Len() > 0 || !errors.Is(res.Err, errEmptyUpstreamStream) {
				t.Fatalf("empty stream: committed=%v body=%q err=%v", res.Committed, rec.Body.String(), res.Err)
			}
			// 200 + Gemini JSON 错误体（非 SSE）：不提交，保留上游文本
			res, rec = runEmptyStreamCase(t, `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`, tc.inbound, tc.upstream, tc.converted)
			if res.Committed || rec.Body.Len() > 0 || !strings.Contains(string(res.Body), "RESOURCE_EXHAUSTED") {
				t.Fatalf("json error: committed=%v body=%q kept=%q", res.Committed, rec.Body.String(), res.Body)
			}
		})
	}
	// 有数据但没有 finishReason 就 EOF：按不完整失败
	res, _ := runEmptyStreamCase(t, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"half\"}]}}]}\n\n", protocol.KindOpenAIChat, protocol.KindGemini, true)
	if !res.Committed || res.StreamErr == nil || !strings.Contains(res.StreamErr.Error(), "before terminal") {
		t.Fatalf("incomplete: committed=%v streamErr=%v", res.Committed, res.StreamErr)
	}
	// 上游中途推 Gemini 错误 chunk：终态失败
	res, rec := runEmptyStreamCase(t, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"a\"}]}}]}\n\ndata: {\"error\":{\"code\":500,\"message\":\"backend died\",\"status\":\"INTERNAL\"}}\n\n", protocol.KindGemini, protocol.KindGemini, false)
	if res.StreamErr == nil || !strings.Contains(res.StreamErr.Error(), "backend died") || !strings.Contains(rec.Body.String(), "backend died") {
		t.Fatalf("error chunk: streamErr=%v body=%s", res.StreamErr, rec.Body.String())
	}
}

func TestForwardStream_GeminiFinishIsTerminal(t *testing.T) {
	body := strings.Join(geminiUpstreamChunks(), "")
	for _, tc := range []struct {
		name              string
		inbound, upstream protocolKind
		converted         bool
		want              string
	}{
		{"passthrough", protocol.KindGemini, protocol.KindGemini, false, `"finishReason":"STOP"`},
		{"to chat", protocol.KindOpenAIChat, protocol.KindGemini, true, "data: [DONE]"},
		{"to anthropic", protocol.KindAnthropic, protocol.KindGemini, true, "event: message_stop"},
		{"to responses", protocol.KindOpenAIResponses, protocol.KindGemini, true, "response.completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, rec := runEmptyStreamCase(t, body, tc.inbound, tc.upstream, tc.converted)
			if res.Err != nil || res.StreamErr != nil || !res.Committed || !res.DownstreamComplete {
				t.Fatalf("res=%+v body=%s", res, rec.Body.String())
			}
			if res.FirstTokenMS == nil {
				t.Fatal("first token time missing")
			}
			if res.Tokens.InputTokens != 3 || res.Tokens.OutputTokens != 2 {
				t.Fatalf("tokens=%+v", res.Tokens)
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("missing %s: %s", tc.want, rec.Body.String())
			}
		})
	}
}

func TestGeminiErrorWriters(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/m:generateContent", nil)
	(&Service{}).writeGatewayError(c, protocol.KindGemini, http.StatusServiceUnavailable, "api_error", "no routes configured")
	var body struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 503 || body.Error.Code != 503 || body.Error.Status != "UNAVAILABLE" || body.Error.Message != "no routes configured" {
		t.Fatalf("gateway error: %d %s", w.Code, w.Body.String())
	}

	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	c, _ = gin.CreateTestContext(rec)
	if err := (&Runtime{Service: &Service{}}).writeStreamTerminalError(c, protocol.KindGemini, "stream_timeout", "idle"); err != nil {
		t.Fatal(err)
	}
	if got := rec.Body.String(); !strings.HasPrefix(got, "data: ") || !strings.Contains(got, `"status":"DEADLINE_EXCEEDED"`) || strings.Contains(got, "[DONE]") {
		t.Fatalf("stream error: %s", got)
	}

	// 上游错误体 → 客户端协议
	svc := &Service{}
	if got := string(svc.convertErrorBody([]byte(`{"error":{"message":"rate","type":"rate_limit_error"}}`), protocol.KindGemini, protocol.KindOpenAIChat, true, 429)); !strings.Contains(got, `"status":"RESOURCE_EXHAUSTED"`) || !strings.Contains(got, `"code":429`) {
		t.Fatalf("chat→gemini error: %s", got)
	}
	gemErr := []byte(`{"error":{"code":400,"message":"bad schema","status":"INVALID_ARGUMENT"}}`)
	if got := string(svc.convertErrorBody(gemErr, protocol.KindOpenAIChat, protocol.KindGemini, true, 400)); !strings.Contains(got, `"type":"invalid_request_error"`) || !strings.Contains(got, "bad schema") {
		t.Fatalf("gemini→chat error: %s", got)
	}
	if got := string(svc.convertErrorBody(gemErr, protocol.KindAnthropic, protocol.KindGemini, true, 400)); !strings.Contains(got, `"type":"error"`) || !strings.Contains(got, "bad schema") {
		t.Fatalf("gemini→anthropic error: %s", got)
	}
}

func TestGeminiJSONArrayWriter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(rec)
	w := newGeminiJSONArrayWriter(c.Writer)
	c.Writer = w
	c.Header("Content-Type", "text/event-stream")
	c.Status(http.StatusOK)
	// 帧可能被拆成多次 Write
	_, _ = w.Write([]byte("data: {\"a\":1}\n"))
	_, _ = w.Write([]byte("\n:\n\n"))
	_, _ = w.WriteString("data: {\"a\":2}\n\n")
	w.Flush()
	w.finish()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type=%s", ct)
	}
	var arr []map[string]int
	if err := json.Unmarshal(rec.Body.Bytes(), &arr); err != nil || len(arr) != 2 || arr[1]["a"] != 2 {
		t.Fatalf("array body %q err=%v", rec.Body.String(), err)
	}

	// 非 SSE（提交前的 JSON 错误）原样透传，finish 不追加任何内容
	rec = &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	c, _ = gin.CreateTestContext(rec)
	w = newGeminiJSONArrayWriter(c.Writer)
	c.Writer = w
	c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"code": 400}})
	w.finish()
	if got := rec.Body.String(); got != `{"error":{"code":400}}` {
		t.Fatalf("passthrough body %q", got)
	}

	// 没写出任何帧：输出空数组
	rec = &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	c, _ = gin.CreateTestContext(rec)
	w = newGeminiJSONArrayWriter(c.Writer)
	c.Writer = w
	c.Header("Content-Type", "text/event-stream")
	w.Flush()
	w.finish()
	if got := strings.TrimSpace(rec.Body.String()); got != "[]" {
		t.Fatalf("empty array %q", got)
	}
}

func TestApplySystemPrompt_Gemini(t *testing.T) {
	rt := &Runtime{Service: &Service{}}
	group := &storage.GatewayGroup{SystemPromptRulesJSON: `[{"text":"RULE","override":true,"key_scope":"all"}]`}
	key := &storage.GatewayKey{ID: 1}
	out, err := rt.applySystemPrompt(group, key, "/v1beta/models/m:generateContent", protocol.KindGemini, []byte(`{"contents":[]}`))
	if err != nil || !strings.Contains(string(out), `"systemInstruction":{"parts":[{"text":"RULE"}]}`) {
		t.Fatalf("inject: %s %v", out, err)
	}
	out, err = rt.applySystemPrompt(group, key, "/v1beta/models/m:streamGenerateContent", protocol.KindGemini, []byte(`{"system_instruction":{"parts":[{"text":"mine"}]}}`))
	if err != nil || !strings.Contains(string(out), `"system_instruction":{"parts":[{"text":"RULE"},{"text":"mine"}]}`) {
		t.Fatalf("override prepend: %s %v", out, err)
	}
	group.SystemPromptRulesJSON = `[{"text":"RULE","override":false,"key_scope":"all"}]`
	out, _ = rt.applySystemPrompt(group, key, "/v1beta/models/m:generateContent", protocol.KindGemini, []byte(`{"systemInstruction":{"parts":[{"text":"mine"}]}}`))
	if strings.Contains(string(out), "RULE") {
		t.Fatalf("no override must keep client prompt: %s", out)
	}
}

// ---------- 端到端：httptest Gemini / Chat 上游 + 临时 sqlite 最小网关 ----------

type geminiE2E struct {
	t        *testing.T
	gateway  *httptest.Server
	svc      *Service
	mu       sync.Mutex
	upCalls  []upstreamCall
	gemKey   string // 走 gemini 上游的组
	chatKey  string // 走 openai_chat 上游的组
	gemGroup uint
}

type upstreamCall struct {
	Path, RawQuery, GoogKey, Auth string
	Body                          map[string]any
}

func (e *geminiE2E) lastCall() upstreamCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.upCalls) == 0 {
		e.t.Fatal("no upstream call")
	}
	return e.upCalls[len(e.upCalls)-1]
}

func (e *geminiE2E) record(r *http.Request) map[string]any {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	e.mu.Lock()
	e.upCalls = append(e.upCalls, upstreamCall{Path: r.URL.Path, RawQuery: r.URL.RawQuery, GoogKey: r.Header.Get("x-goog-api-key"), Auth: r.Header.Get("Authorization"), Body: body})
	e.mu.Unlock()
	return body
}

const e2eGeminiFinal = `{"candidates":[{"content":{"role":"model","parts":[{"text":"lo"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":400,"candidatesTokenCount":50,"thoughtsTokenCount":20,"totalTokenCount":1070},"modelVersion":"gemini-2.5-flash"}`

func newGeminiE2E(t *testing.T) *geminiE2E {
	t.Helper()
	gin.SetMode(gin.TestMode)
	e := &geminiE2E{t: t}

	gemUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := e.record(r)
		if r.Header.Get("x-goog-api-key") != "sk-gemini-up" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"code":401,"message":"API key not valid","status":"UNAUTHENTICATED"}}`)
			return
		}
		if _, bad := body["model"]; bad {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":400,"message":"Unknown name \"model\"","status":"INVALID_ARGUMENT"}}`)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, ":countTokens"):
			_, _ = io.WriteString(w, `{"totalTokens":42}`)
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			if r.URL.Query().Get("alt") != "sse" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Hel\"}]}}],\"usageMetadata\":{\"promptTokenCount\":1000}}\r\n\r\n")
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, "data: "+e2eGeminiFinal+"\r\n\r\n")
		case strings.HasSuffix(r.URL.Path, ":generateContent"):
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"Hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":400,"candidatesTokenCount":50,"thoughtsTokenCount":20,"totalTokenCount":1070}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gemUp.Close)

	chatUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := e.record(r)
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if msgs, _ := body["messages"].([]any); len(msgs) > 0 {
			if m, _ := msgs[len(msgs)-1].(map[string]any); m["content"] == "fail" {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit_error"}}`)
				return
			}
		}
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_9","type":"function","function":{"name":"f","arguments":"{}"},"extra_content":{"google":{"thought_signature":"SIG"}}}]}}],"usage":{"prompt_tokens":8,"completion_tokens":2,"total_tokens":10}}`)
	}))
	t.Cleanup(chatUp.Close)

	db := openGatewayTestDB(t)
	groups := storage.NewGatewayGroups(db)
	keys := storage.NewGatewayKeys(db)
	routes := storage.NewGatewayRoutes(db)
	providers := storage.NewGatewayProviders(db)
	cipher, err := crypto.NewCipher("test-secret-gemini-e2e")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name, baseURL, proto, upKey, clientKey string) uint {
		g := &storage.GatewayGroup{
			Name: name, Status: storage.GatewayGroupStatusActive, RateSortDirection: "asc",
			ModelsMode: storage.GatewayModelsModeManual,
			ModelsJSON: `[{"id":"gemini-2.5-flash","source":"custom"},{"id":"gemini-3-pro-preview","source":"custom"},{"id":"gemini-2.5-pro","source":"custom"}]`,
		}
		if err := groups.Create(g); err != nil {
			t.Fatal(err)
		}
		secret, _ := cipher.Encrypt(upKey)
		p := &storage.GatewayProvider{Name: name + "-p", BaseURL: baseURL, APIKeyCipher: secret, UpstreamProtocol: proto, Enabled: true, AuthStyle: storage.GatewayProviderAuthBoth}
		if err := providers.Create(p); err != nil {
			t.Fatal(err)
		}
		if err := routes.SaveForGroup(g.ID, []storage.GatewayRoute{{
			GatewayGroupID: g.ID, SourceKind: storage.GatewayRouteSourceProvider, GatewayProviderID: p.ID,
			Weight: 1, Enabled: true, RateConvertMode: "custom", RateConvertValue: 1,
		}}); err != nil {
			t.Fatal(err)
		}
		kc, _ := cipher.Encrypt(clientKey)
		if err := keys.Create(&storage.GatewayKey{GroupID: g.ID, Name: name, KeyHash: HashAPIKey(clientKey), KeyPrefix: KeyPrefix(clientKey), KeyCipher: kc, Status: storage.GatewayKeyStatusActive}); err != nil {
			t.Fatal(err)
		}
		return g.ID
	}
	e.gemKey, e.chatKey = "sk-client-gemini-0001", "sk-client-chat-00001"
	e.gemGroup = mk("gem", gemUp.URL, storage.GatewayUpstreamProtocolGemini, "sk-gemini-up", e.gemKey)
	mk("chat", chatUp.URL, storage.GatewayUpstreamProtocolOpenAIChat, "sk-chat-up", e.chatKey)

	e.svc = NewService(groups, keys, routes, storage.NewGatewayUsageLogs(db), storage.NewModelPriceOverrides(db), nil, nil, cipher, nil)
	e.svc.SetProviders(providers)
	r := gin.New()
	RegisterPublicWithoutRoot(r, e.svc)
	e.gateway = httptest.NewServer(r)
	t.Cleanup(e.gateway.Close)
	return e
}

func (e *geminiE2E) do(method, path string, headers map[string]string, body string) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.gateway.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, string(raw)
}

func TestGeminiGatewayEndToEnd(t *testing.T) {
	e := newGeminiE2E(t)
	goog := map[string]string{"x-goog-api-key": e.gemKey}
	bearer := map[string]string{"Authorization": "Bearer " + e.gemKey}
	req := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":2048}}}`

	// 1) Gemini 客户端 → Gemini 上游，非流式：原生透传，上游路径 / 鉴权 / body 正确
	resp, body := e.do(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", goog, req)
	if resp.StatusCode != 200 || !strings.Contains(body, `"text":"Hello"`) {
		t.Fatalf("generate: %d %s", resp.StatusCode, body)
	}
	call := e.lastCall()
	if call.Path != "/v1beta/models/gemini-2.5-flash:generateContent" || call.GoogKey != "sk-gemini-up" || call.Auth != "" {
		t.Fatalf("upstream call: %+v", call)
	}
	if dig := call.Body["generationConfig"].(map[string]any)["thinkingConfig"].(map[string]any)["thinkingBudget"]; dig != float64(2048) {
		t.Fatalf("thinking passthrough: %v", call.Body)
	}

	// 2) 流式默认 JSON 数组（Bearer 鉴权）
	resp, body = e.do(http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent", bearer, req)
	var arr []map[string]any
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") || json.Unmarshal([]byte(body), &arr) != nil || len(arr) != 2 {
		t.Fatalf("json array stream: %d %s %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if c := e.lastCall(); c.Path != "/v1beta/models/gemini-2.5-flash:streamGenerateContent" || c.RawQuery != "alt=sse" {
		t.Fatalf("stream upstream call: %+v", c)
	}

	// 3) alt=sse；模型名后缀映射为 thinkingConfig（gemini-3 → thinkingLevel）
	resp, body = e.do(http.MethodPost, "/v1beta/models/gemini-3-pro-preview(low):streamGenerateContent?alt=sse", goog, `{"contents":[{"parts":[{"text":"x"}]}]}`)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") || strings.Count(body, "data: ") != 2 {
		t.Fatalf("sse stream: %d %s", resp.StatusCode, body)
	}
	call = e.lastCall()
	if call.Path != "/v1beta/models/gemini-3-pro-preview:streamGenerateContent" ||
		call.Body["generationConfig"].(map[string]any)["thinkingConfig"].(map[string]any)["thinkingLevel"] != "low" {
		t.Fatalf("suffix thinking: %+v", call)
	}

	// 4) countTokens：gemini 上游转发；chat 组本地估算
	if resp, body = e.do(http.MethodPost, "/v1beta/models/gemini-2.5-flash:countTokens", goog, req); resp.StatusCode != 200 || strings.TrimSpace(body) != `{"totalTokens":42}` {
		t.Fatalf("countTokens forward: %d %s", resp.StatusCode, body)
	}
	if c := e.lastCall(); c.Path != "/v1beta/models/gemini-2.5-flash:countTokens" {
		t.Fatalf("countTokens upstream: %+v", c)
	}
	resp, body = e.do(http.MethodPost, "/v1beta/models/gemini-2.5-flash:countTokens", map[string]string{"x-goog-api-key": e.chatKey}, `{"contents":[{"parts":[{"text":"`+strings.Repeat("a", 400)+`"}]}]}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"totalTokens":100`) {
		t.Fatalf("countTokens local: %d %s", resp.StatusCode, body)
	}

	// 5) models 列表 / 单个 / 分页 / 404
	resp, body = e.do(http.MethodGet, "/v1beta/models?pageSize=2", goog, "")
	if resp.StatusCode != 200 || !strings.Contains(body, `"name":"models/gemini-2.5-flash"`) || !strings.Contains(body, "nextPageToken") {
		t.Fatalf("models page1: %s", body)
	}
	var page struct {
		Models        []map[string]any `json:"models"`
		NextPageToken string           `json:"nextPageToken"`
	}
	_ = json.Unmarshal([]byte(body), &page)
	resp, body = e.do(http.MethodGet, "/v1beta/models?pageSize=2&pageToken="+page.NextPageToken, goog, "")
	if !strings.Contains(body, "gemini-2.5-pro") || strings.Contains(body, "nextPageToken") {
		t.Fatalf("models page2: %s", body)
	}
	if resp, body = e.do(http.MethodGet, "/v1beta/models/gemini-2.5-pro", goog, ""); resp.StatusCode != 200 || !strings.Contains(body, `"supportedGenerationMethods"`) {
		t.Fatalf("model get: %d %s", resp.StatusCode, body)
	}
	if resp, body = e.do(http.MethodGet, "/v1beta/models/nope", goog, ""); resp.StatusCode != 404 || !strings.Contains(body, `"status":"NOT_FOUND"`) {
		t.Fatalf("model 404: %d %s", resp.StatusCode, body)
	}

	// 6) 错误体 Gemini 格式：鉴权失败 / 未知方法 / 上游 429
	if resp, body = e.do(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", map[string]string{"x-goog-api-key": "sk-wrong"}, req); resp.StatusCode != 401 || !strings.Contains(body, `"status":"UNAUTHENTICATED"`) {
		t.Fatalf("auth error: %d %s", resp.StatusCode, body)
	}
	if resp, body = e.do(http.MethodPost, "/v1beta/models/gemini-2.5-flash:embedContent", goog, req); resp.StatusCode != 404 || !strings.Contains(body, `"status":"NOT_FOUND"`) {
		t.Fatalf("method error: %d %s", resp.StatusCode, body)
	}
	chatGoog := map[string]string{"x-goog-api-key": e.chatKey}

	// 7) Gemini 客户端 → Chat 上游：响应转回 Gemini，签名经 extra_content 还原
	resp, body = e.do(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", chatGoog, `{"contents":[{"parts":[{"text":"tool please"}]}],"tools":[{"functionDeclarations":[{"name":"f"}]}]}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"functionCall"`) || !strings.Contains(body, `"thoughtSignature":"SIG"`) {
		t.Fatalf("gemini←chat: %d %s", resp.StatusCode, body)
	}
	if c := e.lastCall(); c.Path != "/v1/chat/completions" || c.Auth != "Bearer sk-chat-up" {
		t.Fatalf("chat upstream call: %+v", c)
	}
	resp, body = e.do(http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent", chatGoog, `{"contents":[{"parts":[{"text":"hi"}]}]}`)
	if err := json.Unmarshal([]byte(body), &arr); err != nil || resp.StatusCode != 200 || !strings.Contains(body, `"finishReason":"STOP"`) {
		t.Fatalf("gemini←chat stream: %d %s", resp.StatusCode, body)
	}

	// 上游 429 → Gemini 错误体（放在 chat 组最后：429 会让该路由进入冷却）
	if resp, body = e.do(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", chatGoog, `{"contents":[{"parts":[{"text":"fail"}]}]}`); resp.StatusCode != 429 || !strings.Contains(body, `"status":"RESOURCE_EXHAUSTED"`) || !strings.Contains(body, "slow down") {
		t.Fatalf("upstream error: %d %s", resp.StatusCode, body)
	}

	// 8) Chat / Anthropic 客户端 → Gemini 上游
	resp, body = e.do(http.MethodPost, "/v1/chat/completions", bearer, `{"model":"gemini-2.5-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"content":"Hel"`) || !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("chat←gemini stream: %d %s", resp.StatusCode, body)
	}
	if c := e.lastCall(); c.Path != "/v1beta/models/gemini-2.5-flash:streamGenerateContent" || c.RawQuery != "alt=sse" || c.GoogKey != "sk-gemini-up" {
		t.Fatalf("chat→gemini upstream: %+v", c)
	}
	resp, body = e.do(http.MethodPost, "/v1/messages", map[string]string{"x-api-key": e.gemKey}, `{"model":"gemini-2.5-flash","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"type":"message"`) || !strings.Contains(body, "Hello") {
		t.Fatalf("messages←gemini: %d %s", resp.StatusCode, body)
	}

	// 用量：入站 / 上游协议、缓存不重复计算、首字时间
	pageLogs, err := e.svc.Usage.List(storage.GatewayUsageQuery{GatewayGroupID: e.gemGroup, Page: 1, PageSize: 50})
	if err != nil {
		t.Fatal(err)
	}
	var sawGeminiIn, sawChatIn bool
	for _, it := range pageLogs.Items {
		if !it.Success {
			continue
		}
		if it.UpstreamProtocol != "gemini" {
			t.Fatalf("upstream protocol: %+v", it.GatewayUsageLog)
		}
		if it.InputTokens == 600 && it.CacheReadTokens == 400 && it.OutputTokens == 70 && it.ReasoningTokens == 20 {
			if it.InboundProtocol == "gemini" {
				sawGeminiIn = true
			}
			if it.InboundProtocol == "openai_chat" && it.Stream {
				sawChatIn = true
				if it.FirstTokenMS == nil || it.UpstreamEndpoint != "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse" {
					t.Fatalf("chat→gemini usage: %+v", it.GatewayUsageLog)
				}
			}
		}
	}
	if !sawGeminiIn || !sawChatIn {
		t.Fatalf("usage logs missing expected tokens: %+v", pageLogs.Items)
	}
}
