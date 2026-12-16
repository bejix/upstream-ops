package modeleval

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bejix/upstream-ops/backend/storage"
)

// 用例输入限制。
const (
	maxCasePromptBytes   = 64 << 10
	maxCaseOutputTokens  = 128000
	maxConsecutiveFailOK = 100
)

var caseKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)

// ErrBuiltinReadOnly 内置用例只读。
var ErrBuiltinReadOnly = errors.New("内置用例只读，只能启用/停用或克隆")

// CaseInput 自定义用例的创建/更新参数。
type CaseInput struct {
	Key             string          `json:"key"`
	Name            string          `json:"name"`
	Description     string          `json:"description"`
	Prompt          string          `json:"prompt"`
	SystemPrompt    string          `json:"system_prompt"`
	JudgeType       string          `json:"judge_type"`
	JudgeConfig     json.RawMessage `json:"judge_config"`
	MaxOutputTokens int             `json:"max_output_tokens"`
	Temperature     *float64        `json:"temperature"`
	Stream          bool            `json:"stream"`
	Enabled         *bool           `json:"enabled"`
}

// judgeConfigText 判定配置统一保存为紧凑 JSON 文本；前端也可能传 JSON 字符串。
func judgeConfigText(raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", err
		}
		trimmed = strings.TrimSpace(s)
		if trimmed == "" {
			return "", nil
		}
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return "", fmt.Errorf("判定配置不是合法 JSON：%w", err)
	}
	b, _ := json.Marshal(v)
	return string(b), nil
}

// ApplyCaseInput 校验输入并写入自定义用例（创建时 c 为零值）。判定相关内容变化时版本号 +1。
func ApplyCaseInput(c *storage.ModelEvalCase, in CaseInput) error {
	if c.Builtin {
		return ErrBuiltinReadOnly
	}
	creating := c.ID == 0
	if creating {
		key := strings.ToLower(strings.TrimSpace(in.Key))
		if !caseKeyRE.MatchString(key) {
			return errors.New("用例键只能包含小写字母、数字、点、下划线和短横线，长度 2-64")
		}
		if IsBuiltinKey(key) {
			return errors.New("用例键与内置用例冲突")
		}
		c.Key = key
	} else if k := strings.TrimSpace(in.Key); k != "" && !strings.EqualFold(k, c.Key) {
		return errors.New("用例键创建后不能修改")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return errors.New("请填写用例名称")
	}
	if utf8.RuneCountInString(name) > 128 {
		return errors.New("用例名称不能超过 128 个字符")
	}
	if utf8.RuneCountInString(in.Description) > 1000 {
		return errors.New("用例说明不能超过 1000 个字符")
	}
	// 原文逐字节保存（不做 trim），SHA-256 按保存的原文计算
	if strings.TrimSpace(in.Prompt) == "" {
		return errors.New("请填写题目原文")
	}
	if len(in.Prompt) > maxCasePromptBytes || len(in.SystemPrompt) > maxCasePromptBytes {
		return fmt.Errorf("题目原文或系统提示词不能超过 %d 字节", maxCasePromptBytes)
	}
	judgeType := strings.TrimSpace(in.JudgeType)
	if judgeType == "" {
		judgeType = JudgeRegex
	}
	judge, err := JudgeFor(judgeType)
	if err != nil {
		return err
	}
	cfg, err := judgeConfigText(in.JudgeConfig)
	if err != nil {
		return err
	}
	if err := judge.ValidateConfig(json.RawMessage(cfg)); err != nil {
		return err
	}
	if in.MaxOutputTokens < 0 || in.MaxOutputTokens > maxCaseOutputTokens {
		return fmt.Errorf("最大输出 token 需在 0-%d 之间", maxCaseOutputTokens)
	}
	if t := in.Temperature; t != nil && (*t < 0 || *t > 2) {
		return errors.New("temperature 需在 0-2 之间")
	}

	sum := SHA256Hex(in.Prompt)
	changed := creating || c.PromptSHA256 != sum || c.SystemPrompt != in.SystemPrompt ||
		c.JudgeType != judgeType || c.JudgeConfig != cfg || c.MaxOutputTokens != in.MaxOutputTokens ||
		c.Stream != in.Stream || !sameFloatPtr(c.Temperature, in.Temperature)
	c.Name = name
	c.Description = in.Description
	c.Kind = "custom"
	c.Prompt = in.Prompt
	c.PromptSHA256 = sum
	c.SystemPrompt = in.SystemPrompt
	c.JudgeType = judgeType
	c.JudgeConfig = cfg
	c.MaxOutputTokens = in.MaxOutputTokens
	c.Temperature = in.Temperature
	c.Stream = in.Stream
	switch {
	case creating:
		c.Version = 1
		c.Enabled = in.Enabled == nil || *in.Enabled
	case changed:
		c.Version++
	}
	if !creating && in.Enabled != nil {
		c.Enabled = *in.Enabled
	}
	return nil
}

func sameFloatPtr(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// CloneCase 由任意用例（含内置）克隆出可编辑的自定义用例；key 为空时按 "<原键>.copy" 自动取名。
func CloneCase(src *storage.ModelEvalCase, key, name string, exists func(string) bool) (*storage.ModelEvalCase, error) {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		base := src.Key + ".copy"
		if len(base) > 58 {
			base = base[:58]
		}
		key = base
		for i := 2; exists(key) || IsBuiltinKey(key); i++ {
			if i > 999 {
				return nil, errors.New("无法生成可用的用例键，请手动指定")
			}
			key = fmt.Sprintf("%s%d", base, i)
		}
	} else if exists(key) {
		return nil, fmt.Errorf("用例键 %s 已存在", key)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = truncateRunes(src.Name, 120) + "（副本）"
	}
	enabled := true
	out := &storage.ModelEvalCase{}
	err := ApplyCaseInput(out, CaseInput{
		Key: key, Name: name, Description: src.Description, Prompt: src.Prompt, SystemPrompt: src.SystemPrompt,
		JudgeType: src.JudgeType, JudgeConfig: json.RawMessage(src.JudgeConfig), MaxOutputTokens: src.MaxOutputTokens,
		Temperature: src.Temperature, Stream: src.Stream, Enabled: &enabled,
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PlanInput 计划的创建/更新参数。
type PlanInput struct {
	Name    string `json:"name"`
	Enabled *bool  `json:"enabled"`
	RunSpec
	CronSpec             string `json:"cron_spec"`
	Timezone             string `json:"timezone"`
	NotifyPolicy         string `json:"notify_policy"`
	ConsecutiveFailLimit int    `json:"consecutive_fail_limit"`
}

// PlanDeps 计划校验依赖。
type PlanDeps struct {
	Keys  KeyLookup
	Cases interface {
		FindCasesByIDs(ids []uint) ([]storage.ModelEvalCase, error)
	}
}

// ApplyPlanInput 校验输入并写入计划（创建时 p 为零值），同时计算下一次执行时间。
// 计划从停用变为启用时清零连续失败计数与停用原因。
func ApplyPlanInput(p *storage.ModelEvalPlan, in PlanInput, deps PlanDeps, now time.Time) error {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return errors.New("请填写计划名称")
	}
	if utf8.RuneCountInString(name) > 128 {
		return errors.New("计划名称不能超过 128 个字符")
	}
	spec := in.RunSpec
	if err := spec.Normalize(); err != nil {
		return err
	}
	key, err := deps.Keys.FindByID(spec.GatewayKeyID)
	if err != nil {
		return fmt.Errorf("网关密钥 %d 不存在", spec.GatewayKeyID)
	}
	cases, err := deps.Cases.FindCasesByIDs(spec.CaseIDs)
	if err != nil {
		return err
	}
	if len(cases) != len(spec.CaseIDs) {
		return errors.New("部分用例不存在")
	}
	cronSpec := strings.TrimSpace(in.CronSpec)
	tz := strings.TrimSpace(in.Timezone)
	if _, err := loadLocation(tz); err != nil {
		return err
	}
	if cronSpec != "" {
		if err := ValidateCron(cronSpec, tz, now); err != nil {
			return err
		}
	}
	policy := strings.TrimSpace(in.NotifyPolicy)
	if policy == "" {
		policy = NotifyOnChange
	}
	if !validNotifyPolicy(policy) {
		return fmt.Errorf("不支持的通知策略 %q", policy)
	}
	if in.ConsecutiveFailLimit < 0 || in.ConsecutiveFailLimit > maxConsecutiveFailOK {
		return fmt.Errorf("连续失败停用次数需在 0-%d 之间", maxConsecutiveFailOK)
	}

	wasEnabled := p.ID != 0 && p.Enabled
	enabled := p.Enabled
	if p.ID == 0 {
		enabled = true
	}
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	p.Name = name
	applySpecToPlan(p, spec)
	p.GatewayGroupID = key.GroupID
	p.CronSpec = cronSpec
	p.Timezone = tz
	p.NotifyPolicy = policy
	p.ConsecutiveFailLimit = in.ConsecutiveFailLimit
	return SetPlanEnabled(p, enabled, wasEnabled, now)
}

// SetPlanEnabled 设置启用状态并重算下一次执行时间；由停用变为启用时清零连续失败与停用原因。
func SetPlanEnabled(p *storage.ModelEvalPlan, enabled, wasEnabled bool, now time.Time) error {
	p.Enabled = enabled
	if enabled && !wasEnabled {
		p.ConsecutiveFails = 0
		p.DisabledReason = ""
	}
	next, err := ComputeNextRun(p, now)
	if err != nil {
		return err
	}
	p.NextRunAt = next
	return nil
}

// PlanView 计划的 API 视图：展开 JSON 数组字段。
type PlanView struct {
	storage.ModelEvalPlan
	Models    []string `json:"models"`
	CaseIDs   []uint   `json:"case_ids"`
	Protocols []string `json:"protocols"`
	Efforts   []string `json:"efforts"`
	// FingerprintExpect 指纹用例的期望模型族（空 = 只记录）。
	FingerprintExpect []string `json:"fingerprint_expect"`
	// HighCostEffort 含高强度推理（费用提醒）
	HighCostEffort bool `json:"high_cost_effort"`
	// ItemCount 组合数（模型 × 用例 × 协议 × 强度 × 重复）
	ItemCount int `json:"item_count"`
}

// NewPlanView 构造计划视图。
func NewPlanView(p *storage.ModelEvalPlan) PlanView {
	spec := SpecFromPlan(p)
	v := PlanView{ModelEvalPlan: *p, Models: spec.Models, CaseIDs: spec.CaseIDs, Protocols: spec.Protocols, Efforts: spec.Efforts}
	if v.Models == nil {
		v.Models = []string{}
	}
	if v.CaseIDs == nil {
		v.CaseIDs = []uint{}
	}
	if v.Protocols == nil {
		v.Protocols = []string{}
	}
	if v.Efforts == nil {
		v.Efforts = []string{}
	}
	v.FingerprintExpect = spec.FingerprintExpect
	if v.FingerprintExpect == nil {
		v.FingerprintExpect = []string{}
	}
	v.HighCostEffort = slices.ContainsFunc(v.Efforts, IsHighCostEffort)
	repeat := max(p.Repeat, 1)
	efforts := max(len(v.Efforts), 1)
	v.ItemCount = len(v.Models) * len(v.CaseIDs) * len(v.Protocols) * efforts * repeat
	return v
}

// PlanUsesCase 计划是否引用了某个用例。
func PlanUsesCase(p *storage.ModelEvalPlan, caseID uint) bool {
	return slices.Contains(SpecFromPlan(p).CaseIDs, caseID)
}
