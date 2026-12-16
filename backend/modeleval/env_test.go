package modeleval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bejix/upstream-ops/backend/crypto"
	"github.com/bejix/upstream-ops/backend/gateway"
	"github.com/bejix/upstream-ops/backend/notify"
	"github.com/bejix/upstream-ops/backend/storage"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const testGatewayKey = "sk-modeleval-test-key"

func openTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := storage.Open(storage.DBConfig{Driver: storage.DBDriverSQLite, Path: filepath.Join(t.TempDir(), "modeleval.db")})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := storage.AutoMigrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db handle: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// upstreamCall 上游收到的一次请求。
type upstreamCall struct {
	Path      string
	UserAgent string
	Auth      string
	Body      map[string]any
}

// fakeUpstream 模拟 OpenAI Chat / Responses / Anthropic 上游，回答文本与 token 用量可调。
type fakeUpstream struct {
	mu        sync.Mutex
	answer    string
	outTokens int
	status    int
	delay     time.Duration
	calls     []upstreamCall
}

func (u *fakeUpstream) set(answer string, outTokens int) {
	u.mu.Lock()
	u.answer, u.outTokens = answer, outTokens
	u.mu.Unlock()
}

func (u *fakeUpstream) snapshot() []upstreamCall {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]upstreamCall(nil), u.calls...)
}

func (u *fakeUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	u.mu.Lock()
	u.calls = append(u.calls, upstreamCall{Path: r.URL.Path, UserAgent: r.Header.Get("User-Agent"), Auth: r.Header.Get("Authorization") + r.Header.Get("x-api-key"), Body: body})
	answer, outTok, status, delay := u.answer, u.outTokens, u.status, u.delay
	u.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if status >= 400 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"message":"upstream boom","type":"server_error"}}`)
		return
	}
	stream, _ := body["stream"].(bool)
	switch r.URL.Path {
	case "/v1/chat/completions":
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			send := func(s string) {
				_, _ = io.WriteString(w, "data: "+s+"\n\n")
				if fl != nil {
					fl.Flush()
				}
			}
			send(`{"id":"c1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"思考 21"}}]}`)
			time.Sleep(20 * time.Millisecond)
			chunk, _ := json.Marshal(map[string]any{"id": "c1", "object": "chat.completion.chunk", "model": "m",
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": answer}}}})
			send(string(chunk))
			send(`{"id":"c1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
			send(fmt.Sprintf(`{"id":"c1","object":"chat.completion.chunk","model":"m","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":%d,"total_tokens":%d,"completion_tokens_details":{"reasoning_tokens":5}}}`, outTok, 100+outTok))
			send("[DONE]")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "c1", "object": "chat.completion", "model": "m",
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": answer}}},
			"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": outTok, "total_tokens": 100 + outTok},
		})
	case "/v1/responses":
		if stream {
			ev := sseWriter(w)
			ev("response.created", map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_1", "object": "response", "status": "in_progress", "model": "m"}})
			ev("response.reasoning_summary_text.delta", map[string]any{"type": "response.reasoning_summary_text.delta", "delta": "思考 21"})
			time.Sleep(20 * time.Millisecond)
			ev("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "delta": answer})
			ev("response.completed", map[string]any{"type": "response.completed", "response": map[string]any{
				"id": "resp_1", "object": "response", "status": "completed", "model": "m",
				"output": []any{map[string]any{"type": "message", "role": "assistant", "status": "completed",
					"content": []any{map[string]any{"type": "output_text", "text": answer}}}},
				"usage": map[string]any{"input_tokens": 100, "output_tokens": outTok, "total_tokens": 100 + outTok,
					"output_tokens_details": map[string]any{"reasoning_tokens": 5}},
			}})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "resp_1", "object": "response", "status": "completed", "model": "m",
			"output": []any{map[string]any{"type": "message", "role": "assistant", "status": "completed",
				"content": []any{map[string]any{"type": "output_text", "text": answer}}}},
			"usage": map[string]any{"input_tokens": 100, "output_tokens": outTok, "total_tokens": 100 + outTok},
		})
	case "/v1/messages":
		if stream {
			ev := sseWriter(w)
			ev("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "m",
				"content": []any{}, "usage": map[string]any{"input_tokens": 100, "output_tokens": 1}}})
			ev("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "thinking", "thinking": ""}})
			ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "thinking_delta", "thinking": "21?"}})
			ev("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
			time.Sleep(20 * time.Millisecond)
			ev("content_block_start", map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "text", "text": ""}})
			ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "text_delta", "text": answer}})
			ev("content_block_stop", map[string]any{"type": "content_block_stop", "index": 1})
			ev("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]any{"output_tokens": outTok}})
			ev("message_stop", map[string]any{"type": "message_stop"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "m", "stop_reason": "end_turn",
			"content": []any{map[string]any{"type": "thinking", "thinking": "21?"}, map[string]any{"type": "text", "text": answer}},
			"usage":   map[string]any{"input_tokens": 100, "output_tokens": outTok},
		})
	default:
		http.NotFound(w, r)
	}
}

// sseWriter 返回按 "event: / data:" 写 SSE 并 Flush 的函数。
func sseWriter(w http.ResponseWriter) func(event string, data any) {
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	return func(event string, data any) {
		b, _ := json.Marshal(data)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		if fl != nil {
			fl.Flush()
		}
	}
}

// recordingNotifier 记录发出的通知。
type recordingNotifier struct {
	mu   sync.Mutex
	msgs []notify.Message
}

func (n *recordingNotifier) Dispatch(_ context.Context, msg notify.Message) error {
	n.mu.Lock()
	n.msgs = append(n.msgs, msg)
	n.mu.Unlock()
	return nil
}

func (n *recordingNotifier) events() []storage.NotificationEvent {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]storage.NotificationEvent, 0, len(n.msgs))
	for _, m := range n.msgs {
		out = append(out, m.Event)
	}
	return out
}

// testEnv 最小可运行的网关：一个分组、一把密钥、一条直连渠道路由，上游为 httptest。
type testEnv struct {
	db       *gorm.DB
	store    *storage.ModelEvals
	keys     *storage.GatewayKeys
	usage    *storage.GatewayUsageLogs
	svc      *gateway.Service
	router   *gin.Engine
	upstream *fakeUpstream
	notifier *recordingNotifier
	runner   *Runner
	key      *storage.GatewayKey
	group    *storage.GatewayGroup
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := openTestDB(t)
	cipher, err := crypto.NewCipher("modeleval-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	up := &fakeUpstream{answer: "答案是 21。", outTokens: 20}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)

	group := &storage.GatewayGroup{Name: "g", Status: storage.GatewayGroupStatusActive, RetryEnabled: true, FailoverEnabled: true, FailoverMax: 1}
	must(t, db.Create(group).Error)
	upKey, _ := cipher.Encrypt("sk-upstream")
	provider := &storage.GatewayProvider{Name: "p", BaseURL: srv.URL, APIKeyCipher: upKey, UpstreamProtocol: "auto", AuthStyle: "both", Enabled: true, DefaultBillingRate: 1}
	must(t, db.Create(provider).Error)
	keyCipher, _ := cipher.Encrypt(testGatewayKey)
	key := &storage.GatewayKey{GroupID: group.ID, Name: "k", KeyHash: gateway.HashAPIKey(testGatewayKey), KeyPrefix: "sk-mod", KeyCipher: keyCipher, Status: storage.GatewayKeyStatusActive}
	must(t, db.Create(key).Error)
	route := &storage.GatewayRoute{
		GatewayGroupID: group.ID, Position: 1, SourceKind: storage.GatewayRouteSourceProvider, GatewayProviderID: provider.ID,
		Weight: 1, RateConvertMode: "raw", RateConvertValue: 1, BillingRateMultiplier: 1, Enabled: true, UpstreamProtocol: "auto", Concurrency: 100,
	}
	must(t, db.Create(route).Error)
	// 测试模型单价：输入 $1/1M，输出 $10/1M
	must(t, db.Create(&storage.ModelPriceOverride{ModelName: "test-model", BillingMode: "token", InputPricePerToken: 1e-6, OutputPricePerToken: 1e-5, Enabled: true}).Error)

	keys := storage.NewGatewayKeys(db)
	usage := storage.NewGatewayUsageLogs(db)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := gateway.NewService(storage.NewGatewayGroups(db), keys, storage.NewGatewayRoutes(db), usage,
		storage.NewModelPriceOverrides(db), storage.NewChannels(db), nil, cipher, log)
	svc.SetProviders(storage.NewGatewayProviders(db))
	router := gin.New()
	gateway.RegisterPublic(router, svc)

	store := storage.NewModelEvals(db)
	if err := EnsureBuiltins(store, log); err != nil {
		t.Fatalf("ensure builtins: %v", err)
	}
	notifier := &recordingNotifier{}
	runner := NewRunner(RunnerDeps{
		Store: store, Keys: keys,
		Invoker:  &Invoker{Handler: router, Usage: usage, UsageWait: time.Second},
		Pricer:   svc.Pricing,
		Notifier: notifier,
		Log:      log,
	})
	t.Cleanup(func() { runner.Shutdown(5 * time.Second) })
	return &testEnv{db: db, store: store, keys: keys, usage: usage, svc: svc, router: router, upstream: up,
		notifier: notifier, runner: runner, key: key, group: group}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// customCase 建一个自定义 regex 用例。
func (e *testEnv) customCase(t *testing.T, key string, maxTokens int, stream bool) *storage.ModelEvalCase {
	t.Helper()
	c := &storage.ModelEvalCase{}
	must(t, ApplyCaseInput(c, CaseInput{
		Key: key, Name: key, Prompt: "1+20=?", JudgeType: JudgeRegex,
		JudgeConfig: json.RawMessage(`{"pattern":"(^|\\D)21(\\D|$)"}`), MaxOutputTokens: maxTokens, Stream: stream,
	}))
	must(t, e.store.CreateCase(c))
	return c
}

// waitRun 等待运行结束并返回最终记录。
func (e *testEnv) waitRun(t *testing.T, id uint) *storage.ModelEvalRun {
	t.Helper()
	e.runner.Wait()
	run, err := e.store.FindRun(id)
	if err != nil {
		t.Fatal(err)
	}
	return run
}
