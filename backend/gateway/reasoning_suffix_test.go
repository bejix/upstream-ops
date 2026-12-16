package gateway

import (
	"encoding/json"
	"testing"

	"github.com/bejix/upstream-ops/backend/gateway/protocol"
)

func TestExtractMetaFromBodyModelSuffixWins(t *testing.T) {
	_, effort := ExtractMetaFromBody([]byte(`{"model":"gpt-5(high)","reasoning_effort":"low"}`))
	if effort != "high" {
		t.Fatalf("effort = %q, want suffix high", effort)
	}
	_, effort = ExtractMetaFromBody([]byte(`{"model":"claude-sonnet-4-6(20000)"}`))
	if effort != "high" {
		t.Fatalf("budget suffix label = %q", effort)
	}
	_, effort = ExtractMetaFromBody([]byte(`{"model":"o3-xhigh"}`))
	if effort != "xhigh" {
		t.Fatalf("trailing token derivation must still work: %q", effort)
	}
}

// 与 HandleForward 相同的顺序：剥后缀 → 准备上游请求（改 model、协议转换）→ 用后缀意图覆盖推理参数。
func TestModelSuffixAppliedToUpstreamBody(t *testing.T) {
	svc := &Service{}
	body := []byte(`{"model":"claude-sonnet-4-6(16384)","max_tokens":32000,"reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`)
	requested, intent := protocol.ParseReasoningSuffix(ExtractModelFromBody(body))
	if requested != "claude-sonnet-4-6" || !intent.IsSet() {
		t.Fatalf("requested=%q intent=%+v", requested, intent)
	}
	fwd, _, converted, err := svc.prepareUpstreamRequest(body, protocol.KindOpenAIChat, protocol.KindAnthropic, requested, false, "/v1/chat/completions")
	if err != nil || !converted {
		t.Fatalf("prepare err=%v converted=%v", err, converted)
	}
	fwd, err = protocol.ApplyReasoningIntent(protocol.KindAnthropic, fwd, intent)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(fwd, &m); err != nil {
		t.Fatal(err)
	}
	if m["model"] != "claude-sonnet-4-6" {
		t.Fatalf("upstream model = %v, suffix must be stripped", m["model"])
	}
	if th, _ := m["thinking"].(map[string]any); th["type"] != "enabled" || th["budget_tokens"] != float64(16384) {
		t.Fatalf("suffix budget must override body effort: %v", m["thinking"])
	}
}
