package modeleval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bejix/upstream-ops/backend/storage"
	"github.com/robfig/cron/v3"
)

// 运行规格的取值范围。
const (
	maxRepeat           = 20
	maxConcurrency      = 16
	defaultConcurrency  = 2
	minTimeoutSec       = 10
	maxTimeoutSec       = 1800
	defaultTimeoutSec   = 300
	hardMaxItemsPerRun  = 500
	MinCronInterval     = 15 * time.Minute
	cronIntervalSamples = 200
)

// RunSpec 一次运行（或一个计划）的组合配置。
type RunSpec struct {
	GatewayKeyID uint     `json:"gateway_key_id"`
	Models       []string `json:"models"`
	CaseIDs      []uint   `json:"case_ids"`
	Protocols    []string `json:"protocols"`
	// Efforts 推理强度；空串表示不发送推理参数。未填时等同 [""]。
	Efforts     []string `json:"efforts"`
	Repeat      int      `json:"repeat"`
	Concurrency int      `json:"concurrency"`
	TimeoutSec  int      `json:"timeout_sec"`
	// MaxItems 组合数上限（0 = 用全局设置）；MaxCostUSD 单次费用上限（0 = 不限）。
	MaxItems   int     `json:"max_items"`
	MaxCostUSD float64 `json:"max_cost_usd"`
	// FingerprintExpect 指纹用例的期望模型族（空 = 只记录）；FingerprintTopK 期望命中前 K 名（0 = Top-1）。
	FingerprintExpect []string `json:"fingerprint_expect,omitempty"`
	FingerprintTopK   int      `json:"fingerprint_top_k,omitempty"`
}

// Normalize 去重、去空白并补默认值；返回第一个校验错误。
func (s *RunSpec) Normalize() error {
	if s.GatewayKeyID == 0 {
		return errors.New("请选择网关密钥")
	}
	s.Models = dedupeStrings(s.Models, strings.TrimSpace)
	if len(s.Models) == 0 {
		return errors.New("至少选择一个模型")
	}
	seen := map[uint]bool{}
	ids := s.CaseIDs[:0:0]
	for _, id := range s.CaseIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	s.CaseIDs = ids
	if len(s.CaseIDs) == 0 {
		return errors.New("至少选择一个用例")
	}
	s.Protocols = dedupeStrings(s.Protocols, func(v string) string { return strings.ToLower(strings.TrimSpace(v)) })
	if len(s.Protocols) == 0 {
		return errors.New("至少选择一个协议")
	}
	for _, p := range s.Protocols {
		if _, _, err := protocolRoute(p); err != nil {
			return err
		}
	}
	efforts := make([]string, 0, len(s.Efforts))
	seenEffort := map[string]bool{}
	for _, e := range s.Efforts {
		v, ok := normalizeEffort(strings.TrimSpace(e))
		if !ok {
			return fmt.Errorf("不支持的推理强度 %q", e)
		}
		if !seenEffort[v] {
			seenEffort[v] = true
			efforts = append(efforts, v)
		}
	}
	if len(efforts) == 0 {
		efforts = []string{""}
	}
	s.Efforts = efforts
	if s.Repeat <= 0 {
		s.Repeat = 1
	}
	if s.Repeat > maxRepeat {
		return fmt.Errorf("重复次数不能超过 %d", maxRepeat)
	}
	if s.Concurrency <= 0 {
		s.Concurrency = defaultConcurrency
	}
	if s.Concurrency > maxConcurrency {
		s.Concurrency = maxConcurrency
	}
	if s.TimeoutSec <= 0 {
		s.TimeoutSec = defaultTimeoutSec
	}
	if s.TimeoutSec < minTimeoutSec {
		s.TimeoutSec = minTimeoutSec
	}
	if s.TimeoutSec > maxTimeoutSec {
		s.TimeoutSec = maxTimeoutSec
	}
	if s.MaxItems < 0 {
		s.MaxItems = 0
	}
	if s.MaxCostUSD < 0 {
		return errors.New("费用上限不能为负数")
	}
	fe, err := NormalizeFingerprintExpect(s.FingerprintExpect, s.FingerprintTopK)
	if err != nil {
		return err
	}
	s.FingerprintExpect, s.FingerprintTopK = fe.Families, fe.TopK
	return nil
}

// ItemCount 组合数（不展开）。
func (s RunSpec) ItemCount() int {
	return len(s.Models) * len(s.CaseIDs) * len(s.Protocols) * len(s.Efforts) * s.Repeat
}

func dedupeStrings(in []string, norm func(string) string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, v := range in {
		v = norm(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// Item 一个待执行的组合。
type Item struct {
	Index       int
	Model       string
	Case        *storage.ModelEvalCase
	Protocol    string
	Effort      string
	RepeatIndex int
}

// ErrTooManyItems 组合数超过上限。
type ErrTooManyItems struct {
	Count, Limit int
}

func (e *ErrTooManyItems) Error() string {
	return fmt.Sprintf("组合数 %d 超过单次上限 %d，请减少模型 / 用例 / 协议 / 强度或重复次数", e.Count, e.Limit)
}

// EffectiveMaxItems 计划上限优先，其次全局设置；都不超过硬上限 500。
func EffectiveMaxItems(specMax, settingsMax int) int {
	limit := specMax
	if limit <= 0 {
		limit = settingsMax
	}
	if limit <= 0 {
		limit = storage.DefaultModelEvalMaxItemsPerRun
	}
	if limit > hardMaxItemsPerRun {
		limit = hardMaxItemsPerRun
	}
	return limit
}

// Expand 按 模型 × 用例 × 协议 × 强度 × 重复 展开组合；cases 按 spec.CaseIDs 的顺序取用。
func Expand(spec RunSpec, cases []storage.ModelEvalCase, limit int) ([]Item, error) {
	if n := spec.ItemCount(); limit > 0 && n > limit {
		return nil, &ErrTooManyItems{Count: n, Limit: limit}
	}
	byID := make(map[uint]*storage.ModelEvalCase, len(cases))
	for i := range cases {
		byID[cases[i].ID] = &cases[i]
	}
	items := make([]Item, 0, spec.ItemCount())
	for _, model := range spec.Models {
		for _, id := range spec.CaseIDs {
			c, ok := byID[id]
			if !ok {
				return nil, fmt.Errorf("用例 %d 不存在", id)
			}
			for _, proto := range spec.Protocols {
				for _, effort := range spec.Efforts {
					for r := range spec.Repeat {
						items = append(items, Item{
							Index: len(items), Model: model, Case: c, Protocol: proto, Effort: effort, RepeatIndex: r,
						})
					}
				}
			}
		}
	}
	return items, nil
}

func hashKey(parts ...string) string {
	h := sha256.New()
	for i, p := range parts {
		if i > 0 {
			h.Write([]byte{0})
		}
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SeriesKey 序列键：计划 × 模型 × 用例 × 协议 × 强度（通知去重）。
func SeriesKey(planID uint, model, caseKey, protocolName, effort string) string {
	return hashKey("series", strconv.FormatUint(uint64(planID), 10), model, caseKey, protocolName, effort)
}

// ComboKey 组合键：模型 × 用例 × 协议 × 强度，不分计划（费用预估取历史用量）。
func ComboKey(model, caseKey, protocolName, effort string) string {
	return hashKey("combo", model, caseKey, protocolName, effort)
}

// budgetStateKey 每日预算提醒的去重键。
func budgetStateKey(planID uint) string {
	return hashKey("budget", strconv.FormatUint(uint64(planID), 10))
}

// ---------- cron ----------

// loadLocation 解析时区；空串用服务器本地时区。
func loadLocation(tz string) (*time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("无效的时区 %q", tz)
	}
	return loc, nil
}

func parseCron(spec string) (cron.Schedule, error) {
	spec = strings.TrimSpace(spec)
	if strings.HasPrefix(spec, "TZ=") || strings.HasPrefix(spec, "CRON_TZ=") {
		return nil, errors.New("cron 表达式不要带 TZ=，请使用时区字段")
	}
	sched, err := cron.ParseStandard(spec)
	if err != nil {
		return nil, fmt.Errorf("无效的 cron 表达式：%w", err)
	}
	return sched, nil
}

// ValidateCron 校验 5 字段标准 cron 与时区，并要求相邻两次执行间隔不小于 15 分钟。
func ValidateCron(spec, tz string, now time.Time) error {
	sched, err := parseCron(spec)
	if err != nil {
		return err
	}
	loc, err := loadLocation(tz)
	if err != nil {
		return err
	}
	prev := sched.Next(now.In(loc))
	if prev.IsZero() {
		return errors.New("cron 表达式没有下一次执行时间")
	}
	for range cronIntervalSamples {
		next := sched.Next(prev)
		if next.IsZero() {
			break
		}
		if gap := next.Sub(prev); gap < MinCronInterval {
			return fmt.Errorf("cron 执行间隔 %s 小于最小间隔 %s", gap, MinCronInterval)
		}
		prev = next
	}
	return nil
}

// NextRunTime 计算 after 之后的下一次执行时间（UTC、截到秒，便于条件 UPDATE 精确比较）。
func NextRunTime(spec, tz string, after time.Time) (time.Time, error) {
	sched, err := parseCron(spec)
	if err != nil {
		return time.Time{}, err
	}
	loc, err := loadLocation(tz)
	if err != nil {
		return time.Time{}, err
	}
	next := sched.Next(after.In(loc))
	if next.IsZero() {
		return time.Time{}, errors.New("cron 表达式没有下一次执行时间")
	}
	return normalizeScheduleTime(next), nil
}

func normalizeScheduleTime(t time.Time) time.Time {
	return t.UTC().Truncate(time.Second)
}

// ---------- 计划 <-> 规格 ----------

// SpecFromPlan 从计划还原运行规格。
func SpecFromPlan(p *storage.ModelEvalPlan) RunSpec {
	spec := RunSpec{
		GatewayKeyID: p.GatewayKeyID,
		Repeat:       p.Repeat,
		Concurrency:  p.Concurrency,
		TimeoutSec:   p.TimeoutSec,
		MaxItems:     p.MaxItemsPerRun,
		MaxCostUSD:   p.MaxCostPerRunUSD,
	}
	_ = json.Unmarshal([]byte(p.ModelsJSON), &spec.Models)
	_ = json.Unmarshal([]byte(p.CaseIDsJSON), &spec.CaseIDs)
	_ = json.Unmarshal([]byte(p.ProtocolsJSON), &spec.Protocols)
	_ = json.Unmarshal([]byte(p.EffortsJSON), &spec.Efforts)
	_ = json.Unmarshal([]byte(p.FingerprintExpectJSON), &spec.FingerprintExpect)
	spec.FingerprintTopK = p.FingerprintTopK
	return spec
}

// applySpecToPlan 把归一后的规格写回计划字段。
func applySpecToPlan(p *storage.ModelEvalPlan, spec RunSpec) {
	p.GatewayKeyID = spec.GatewayKeyID
	p.ModelsJSON = mustJSON(spec.Models)
	p.CaseIDsJSON = mustJSON(spec.CaseIDs)
	p.ProtocolsJSON = mustJSON(spec.Protocols)
	p.EffortsJSON = mustJSON(spec.Efforts)
	p.Repeat = spec.Repeat
	p.Concurrency = spec.Concurrency
	p.TimeoutSec = spec.TimeoutSec
	p.MaxItemsPerRun = spec.MaxItems
	p.MaxCostPerRunUSD = spec.MaxCostUSD
	p.FingerprintExpectJSON = mustJSON(spec.FingerprintExpect)
	p.FingerprintTopK = spec.FingerprintTopK
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}
