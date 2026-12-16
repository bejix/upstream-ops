package modeleval

import (
	"context"
	"fmt"
	"sort"
	"unicode/utf8"

	"github.com/bejix/upstream-ops/backend/gateway"
	"github.com/bejix/upstream-ops/backend/storage"
)

// Pricer 模型价格（由 gateway.PricingCatalog 实现）。
type Pricer interface {
	Resolve(model string) gateway.ModelPricing
}

// ComboHistory 同组合最近一次用量（由 storage.ModelEvals 实现）。
type ComboHistory interface {
	LastComboUsage(comboKey string) (*storage.ModelEvalResult, error)
}

// promptOverheadTokens 每次请求在提示词之外的估算开销（角色、格式等）。
const promptOverheadTokens = 16

// approxPromptTokens 粗估提示词 token：按字符数计（中文约 1 字 1 token，英文偏保守）。
func approxPromptTokens(p PromptSpec) int {
	return utf8.RuneCountInString(p.System) + utf8.RuneCountInString(p.User) + promptOverheadTokens
}

// ItemEstimate 单个组合的预估。
type ItemEstimate struct {
	Model        string  `json:"model"`
	CaseKey      string  `json:"case_key"`
	Protocol     string  `json:"protocol"`
	Effort       string  `json:"effort"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	Cost         float64 `json:"cost"`
	FromHistory  bool    `json:"from_history"`
	Priced       bool    `json:"priced"`
}

// Estimate 一次运行的预估。
type Estimate struct {
	Items       int     `json:"items"`
	MaxItems    int     `json:"max_items"`
	TotalCost   float64 `json:"total_cost"`
	FromHistory int     `json:"from_history"`
	// Unpriced 定价目录里查不到 token 单价的模型（按 0 计入，运行中仍按实际费用累计）
	Unpriced []string `json:"unpriced_models"`
	// Groups 按 模型 × 用例 × 协议 × 强度 汇总（重复次数已乘入）
	Groups         []ItemEstimate `json:"groups"`
	MaxCostUSD     float64        `json:"max_cost_usd"`
	ExceedsMaxCost bool           `json:"exceeds_max_cost"`
	DailyBudgetUSD float64        `json:"daily_budget_usd"`
	DailySpentUSD  float64        `json:"daily_spent_usd"`
	ExceedsDaily   bool           `json:"exceeds_daily_budget"`
	HighCostEffort bool           `json:"high_cost_effort"`
}

// priceTokens 按单价计算费用；按次计费模型用 PerRequestPrice。返回 (费用, 是否有价)。
func priceTokens(p gateway.ModelPricing, in, out int) (float64, bool) {
	if p.BillingMode == gateway.BillingModePerRequest && p.PerRequestPrice > 0 {
		return p.PerRequestPrice, true
	}
	if !p.HasTokenPrice() {
		return 0, false
	}
	return float64(in)*p.InputPricePerToken + float64(out)*p.OutputPricePerToken, true
}

// estimateItem 优先用同组合上次的 token 用量；没有历史时输入按提示词长度、输出按 MaxOutputTokens。
func estimateItem(pricer Pricer, history ComboHistory, it Item, prompt PromptSpec) ItemEstimate {
	est := ItemEstimate{Model: it.Model, CaseKey: it.Case.Key, Protocol: it.Protocol, Effort: it.Effort}
	var last *storage.ModelEvalResult
	if history != nil {
		last, _ = history.LastComboUsage(ComboKey(it.Model, it.Case.Key, it.Protocol, it.Effort))
	}
	if last != nil {
		est.InputTokens = last.InputTokens + last.CacheReadTokens
		est.OutputTokens = last.OutputTokens
		est.FromHistory = true
	} else {
		est.InputTokens = approxPromptTokens(prompt)
		est.OutputTokens = effectiveMaxTokens(prompt)
	}
	if pricer != nil {
		est.Cost, est.Priced = priceTokens(pricer.Resolve(it.Model), est.InputTokens, est.OutputTokens)
	}
	return est
}

// EstimateItems 预估整批组合的费用，并返回每个组合的预估值（与 items 下标对应）。
func EstimateItems(pricer Pricer, history ComboHistory, items []Item) (*Estimate, []float64, error) {
	out := &Estimate{Items: len(items), Unpriced: []string{}, Groups: []ItemEstimate{}}
	per := make([]float64, len(items))
	unpriced := map[string]bool{}
	groups := map[string]*ItemEstimate{}
	var order []string
	cache := map[string]ItemEstimate{}
	for i, it := range items {
		if IsHighCostEffort(it.Effort) {
			out.HighCostEffort = true
		}
		key := ComboKey(it.Model, it.Case.Key, it.Protocol, it.Effort)
		est, ok := cache[key]
		if !ok {
			exec, err := ExecutorFor(it.Case)
			if err != nil {
				return nil, nil, err
			}
			prompts, err := exec.Prompts(context.Background(), it.Case)
			if err != nil {
				return nil, nil, fmt.Errorf("用例 %s：%w", it.Case.Key, err)
			}
			est = ItemEstimate{Model: it.Model, CaseKey: it.Case.Key, Protocol: it.Protocol, Effort: it.Effort, Priced: true}
			for _, p := range prompts {
				one := estimateItem(pricer, history, it, p)
				est.InputTokens += one.InputTokens
				est.OutputTokens += one.OutputTokens
				est.Cost += one.Cost
				est.FromHistory = one.FromHistory
				est.Priced = est.Priced && one.Priced
			}
			cache[key] = est
		}
		per[i] = est.Cost
		out.TotalCost += est.Cost
		if est.FromHistory {
			out.FromHistory++
		}
		if !est.Priced {
			unpriced[it.Model] = true
		}
		if g, ok := groups[key]; ok {
			g.InputTokens += est.InputTokens
			g.OutputTokens += est.OutputTokens
			g.Cost += est.Cost
		} else {
			cp := est
			groups[key] = &cp
			order = append(order, key)
		}
	}
	for _, k := range order {
		out.Groups = append(out.Groups, *groups[k])
	}
	for m := range unpriced {
		out.Unpriced = append(out.Unpriced, m)
	}
	sort.Strings(out.Unpriced)
	return out, per, nil
}
