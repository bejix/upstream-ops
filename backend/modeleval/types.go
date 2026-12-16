// Package modeleval 内置模型测试库：在进程内走真实网关路由调用模型，按用例判定结果，
// 支持定时计划、费用控制与通知。
//
// 包名不用 modeltest：Go 会把 *_test.go 当成测试文件，modeltest.go 之类的文件名容易混淆。
package modeleval

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/bejix/upstream-ops/backend/gateway/protocol"
	"github.com/bejix/upstream-ops/backend/global"
	"github.com/bejix/upstream-ops/backend/storage"
)

// UserAgent 测试请求专用 User-Agent，网关用量面板可据此筛选。
var UserAgent = "UpstreamOps-ModelEval/" + global.VERSION

// 入站协议（本阶段不含 gemini）。
const (
	ProtocolChat      = "chat"
	ProtocolResponses = "responses"
	ProtocolAnthropic = "anthropic"
)

// SupportedProtocols 支持的入站协议。
var SupportedProtocols = []string{ProtocolChat, ProtocolResponses, ProtocolAnthropic}

// protocolRoute 协议对应的网关路径与协议类型。
func protocolRoute(name string) (path string, kind protocol.Kind, err error) {
	switch name {
	case ProtocolChat:
		return "/v1/chat/completions", protocol.KindOpenAIChat, nil
	case ProtocolResponses:
		return "/v1/responses", protocol.KindOpenAIResponses, nil
	case ProtocolAnthropic:
		return "/v1/messages", protocol.KindAnthropic, nil
	}
	return "", "", fmt.Errorf("不支持的协议 %q", name)
}

// EffortOptions 可选推理强度；空串表示不发送推理参数（上游默认）。
var EffortOptions = []string{"", "none", "minimal", "low", "medium", "high", "xhigh", "max", "auto"}

// normalizeEffort 归一强度名；不认识的返回 ok=false。
func normalizeEffort(raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	if v := protocol.NormalizeReasoningLevel(raw); v != "" {
		return v, true
	}
	return "", false
}

// IsHighCostEffort 高强度推理（费用提醒）：high / xhigh / max，以及 Anthropic 下按 high 处理的 auto。
func IsHighCostEffort(effort string) bool {
	switch effort {
	case "high", "xhigh", "max", "auto":
		return true
	}
	return false
}

// 判定器类型。
const (
	JudgeRegex  = "regex"
	JudgeManual = "manual"
	// JudgeFingerprint 见 fingerprint.go；JudgeHTML 见 pelican.go。
	JudgeFingerprint = "fingerprint"
)

// 通知策略。
const (
	NotifyOnChange = "on_change"
	NotifyOnFail   = "on_fail"
	NotifyAlways   = "always"
	NotifyNever    = "never"
)

func validNotifyPolicy(p string) bool {
	switch p {
	case NotifyOnChange, NotifyOnFail, NotifyAlways, NotifyNever:
		return true
	}
	return false
}

// PromptSpec 一次请求的提示词与参数。
type PromptSpec struct {
	System          string
	User            string
	MaxOutputTokens int
	Temperature     *float64
	Stream          bool
	// ExpectedCount 指纹挑战要求的数字个数（其他用例为 0），随输出传给判定器。
	ExpectedCount int
}

// CaseExecutor 根据用例生成本次要发的请求（一般 1 个；指纹用例每次随机生成 3 个挑战）。
type CaseExecutor interface {
	Prompts(ctx context.Context, c *storage.ModelEvalCase) ([]PromptSpec, error)
}

// ModelOutput 一次请求的模型输出。Text 为最终回答（不含推理内容）。
type ModelOutput struct {
	Text         string
	Reasoning    string
	FinishReason string
	// ExpectedCount 对应提示词的 ExpectedCount。
	ExpectedCount int
}

// Verdict 判定结果。
type Verdict struct {
	Status      string         `json:"status"`
	Score       *float64       `json:"score,omitempty"`
	NeedsReview bool           `json:"needs_review,omitempty"`
	Detail      map[string]any `json:"detail,omitempty"`
}

// Judge 判定器。
type Judge interface {
	Type() string
	ValidateConfig(raw json.RawMessage) error
	Judge(ctx context.Context, c *storage.ModelEvalCase, outs []ModelOutput) (Verdict, error)
}
