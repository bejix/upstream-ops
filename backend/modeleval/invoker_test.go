package modeleval

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bejix/upstream-ops/backend/gateway"
	"github.com/bejix/upstream-ops/backend/storage"
)

func TestInvoker_ChatStreamThroughRealEngine(t *testing.T) {
	env := newTestEnv(t)
	inv := &Invoker{Handler: env.router, Usage: env.usage}
	res := inv.Invoke(context.Background(), InvokeRequest{
		GatewayKeyID: env.key.ID, Protocol: ProtocolChat, Model: "test-model",
		Prompt: PromptSpec{User: "1+20=?", MaxOutputTokens: 1024, Stream: true}, Effort: "high",
	})
	if res.Err != nil {
		t.Fatalf("invoke err: %v", res.Err)
	}
	if res.HTTPStatus != http.StatusOK {
		t.Fatalf("status = %d body=%s", res.HTTPStatus, res.Body)
	}
	if res.RequestID == "" {
		t.Fatal("missing request id header")
	}
	if res.Output.Text != "答案是 21。" {
		t.Fatalf("text = %q", res.Output.Text)
	}
	if !strings.Contains(res.Output.Reasoning, "21") {
		t.Fatalf("reasoning = %q", res.Output.Reasoning)
	}
	if res.ClientFirstTokenMS == nil {
		t.Fatal("client first token not measured")
	}
	if res.FinalUsage == nil || len(res.Attempts) == 0 {
		t.Fatal("usage log not found by request id")
	}
	if res.FinalUsage.RequestID != res.RequestID || res.FinalUsage.OutputTokens != 20 {
		t.Fatalf("usage = %+v", res.FinalUsage)
	}
	if res.FinalUsage.ReasoningEffort != "high" {
		t.Fatalf("usage effort echo = %q", res.FinalUsage.ReasoningEffort)
	}
	calls := env.upstream.snapshot()
	if len(calls) != 1 {
		t.Fatalf("upstream calls = %d", len(calls))
	}
	if !strings.HasPrefix(calls[0].UserAgent, "UpstreamOps-ModelEval/") {
		t.Fatalf("upstream UA = %q", calls[0].UserAgent)
	}
	if calls[0].Body["reasoning_effort"] != "high" {
		t.Fatalf("upstream body reasoning_effort = %v", calls[0].Body["reasoning_effort"])
	}
	if calls[0].Body["model"] != "test-model" {
		t.Fatalf("upstream model = %v", calls[0].Body["model"])
	}
}

func TestInvoker_ResponsesAndAnthropic(t *testing.T) {
	env := newTestEnv(t)
	inv := &Invoker{Handler: env.router, Usage: env.usage}
	for _, proto := range []string{ProtocolResponses, ProtocolAnthropic} {
		res := inv.Invoke(context.Background(), InvokeRequest{
			GatewayKeyID: env.key.ID, Protocol: proto, Model: "test-model",
			Prompt: PromptSpec{User: "1+20=?", MaxOutputTokens: 4096}, Effort: "low",
		})
		if res.Err != nil || res.HTTPStatus != http.StatusOK {
			t.Fatalf("%s: err=%v status=%d body=%s", proto, res.Err, res.HTTPStatus, res.Body)
		}
		if res.Output.Text != "答案是 21。" {
			t.Fatalf("%s text = %q", proto, res.Output.Text)
		}
		if res.FinalUsage == nil {
			t.Fatalf("%s: usage missing", proto)
		}
	}
	calls := env.upstream.snapshot()
	if len(calls) != 2 {
		t.Fatalf("calls = %d", len(calls))
	}
	if r, _ := calls[0].Body["reasoning"].(map[string]any); r == nil || r["effort"] != "low" {
		t.Fatalf("responses reasoning = %v", calls[0].Body["reasoning"])
	}
	th, _ := calls[1].Body["thinking"].(map[string]any)
	if th == nil || th["type"] != "enabled" {
		t.Fatalf("anthropic thinking = %v", calls[1].Body["thinking"])
	}
	if b, _ := th["budget_tokens"].(float64); b <= 0 || b >= 4096 {
		t.Fatalf("anthropic budget = %v", th["budget_tokens"])
	}
}

func TestInternalAuth_CannotBeForgedFromHTTP(t *testing.T) {
	env := newTestEnv(t)
	body := `{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`
	forged := []map[string]string{
		nil,
		{"X-Internal-Gateway-Key": "1"},
		{"X-Upstream-Ops-Internal": "1", "X-Gateway-Key-Id": "1"},
		{"Authorization": "Bearer internal:1"},
	}
	for _, h := range forged {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range h {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("headers %v: status = %d, want 401", h, rec.Code)
		}
	}
	if n := len(env.upstream.snapshot()); n != 0 {
		t.Fatalf("forged requests reached upstream %d times", n)
	}

	// 真实密钥照常可用
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testGatewayKey)
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("real key status = %d body=%s", rec.Code, rec.Body.String())
	}

	// 进程内鉴权仍校验密钥状态
	must(t, env.db.Model(&storage.GatewayKey{}).Where("id = ?", env.key.ID).Update("status", storage.GatewayKeyStatusDisabled).Error)
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req = req.WithContext(gateway.WithInternalGatewayKey(req.Context(), env.key.ID))
	rec = httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled key via internal auth: status = %d", rec.Code)
	}
	// 不存在的密钥 ID
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req = req.WithContext(gateway.WithInternalGatewayKey(req.Context(), 9999))
	rec = httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown key via internal auth: status = %d", rec.Code)
	}
}
