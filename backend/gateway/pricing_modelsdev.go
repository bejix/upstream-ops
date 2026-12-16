package gateway

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// models.dev（https://models.dev，MIT，见 pricing/models_dev_LICENSE）是网关统一的官方参考价来源。
//
// 只收录原厂平台的价格，按下面的顺序决定同名模型归属（alibaba 会转售其它家的模型，放最后）。
// 不在转售平台之间投票，也不取最便宜的一家。
var modelsDevFirstPartyProviders = []string{
	"openai", "anthropic", "google", "xai", "deepseek",
	"mistral", "moonshotai", "zhipuai", "minimax", "alibaba",
}

// 内置快照：原厂平台中有价格的模型，仅保留 cost/status 字段。
// 刷新方式见 pricing/README.md。
//
//go:embed pricing/models_dev_snapshot.json
var modelsDevSnapshotJSON []byte

const (
	modelsDevCacheFile = "models_dev_prices.json"
	modelsDevETagFile  = "models_dev_prices.etag"
	// modelsDevMaxBytes 完整 api.json 2026-12 约 7MB，留足增长空间。
	modelsDevMaxBytes = 64 << 20
)

type modelsDevTier struct {
	Input      *float64 `json:"input,omitempty"`
	Output     *float64 `json:"output,omitempty"`
	CacheRead  *float64 `json:"cache_read,omitempty"`
	CacheWrite *float64 `json:"cache_write,omitempty"`
	Tier       struct {
		Type string `json:"type"`
		Size int    `json:"size"`
	} `json:"tier"`
}

// modelsDevCost 单位：美元 / 百万 token。
type modelsDevCost struct {
	Input       *float64        `json:"input,omitempty"`
	Output      *float64        `json:"output,omitempty"`
	CacheRead   *float64        `json:"cache_read,omitempty"`
	CacheWrite  *float64        `json:"cache_write,omitempty"`
	Reasoning   *float64        `json:"reasoning,omitempty"`
	InputAudio  *float64        `json:"input_audio,omitempty"`
	OutputAudio *float64        `json:"output_audio,omitempty"`
	Tiers       []modelsDevTier `json:"tiers,omitempty"`
}

type modelsDevModel struct {
	Cost   *modelsDevCost `json:"cost,omitempty"`
	Status string         `json:"status,omitempty"`
}

type modelsDevProvider struct {
	Models map[string]modelsDevModel `json:"models"`
}

// trimModelsDev 从完整 api.json（或已裁剪的快照）取出原厂平台的有价模型。
func trimModelsDev(body []byte) (map[string]modelsDevProvider, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	out := make(map[string]modelsDevProvider, len(modelsDevFirstPartyProviders))
	total := 0
	for _, id := range modelsDevFirstPartyProviders {
		data, ok := raw[id]
		if !ok {
			continue
		}
		var p modelsDevProvider
		if err := json.Unmarshal(data, &p); err != nil {
			return nil, fmt.Errorf("provider %s: %w", id, err)
		}
		models := make(map[string]modelsDevModel, len(p.Models))
		for name, m := range p.Models {
			if m.Cost == nil || m.Cost.Input == nil || m.Cost.Output == nil {
				continue
			}
			models[name] = modelsDevModel{Cost: m.Cost, Status: m.Status}
		}
		out[id] = modelsDevProvider{Models: models}
		total += len(models)
	}
	if total == 0 {
		return nil, errors.New("no first-party priced models")
	}
	return out, nil
}

// buildModelsDevIndex 以小写模型 ID 为键；同名时按原厂顺序取第一个，已弃用的条目让位给未弃用的。
func buildModelsDevIndex(providers map[string]modelsDevProvider) map[string]ModelPricing {
	index := map[string]ModelPricing{}
	deprecated := map[string]bool{}
	for _, provider := range modelsDevFirstPartyProviders {
		p, ok := providers[provider]
		if !ok {
			continue
		}
		names := make([]string, 0, len(p.Models))
		for name := range p.Models {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			m := p.Models[name]
			key := strings.ToLower(strings.TrimSpace(name))
			isDeprecated := strings.EqualFold(m.Status, "deprecated")
			if _, exists := index[key]; exists && (isDeprecated || !deprecated[key]) {
				continue
			}
			index[key] = modelsDevPricing(provider, name, m.Cost)
			deprecated[key] = isDeprecated
		}
	}
	return index
}

func perToken(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v / 1e6
}

func modelsDevPricing(provider, name string, cost *modelsDevCost) ModelPricing {
	p := ModelPricing{
		ModelName:                  strings.ToLower(name),
		Source:                     PriceSourceModelsDev + ":" + provider + "/" + name,
		BillingMode:                BillingModeToken,
		InputPricePerToken:         perToken(cost.Input),
		OutputPricePerToken:        perToken(cost.Output),
		CacheReadPricePerToken:     perToken(cost.CacheRead),
		CacheCreationPricePerToken: perToken(cost.CacheWrite),
		ReasoningPricePerToken:     perToken(cost.Reasoning),
	}
	for _, t := range cost.Tiers {
		if t.Tier.Type != "context" || t.Tier.Size <= 0 {
			continue
		}
		p.ContextTiers = append(p.ContextTiers, ContextPriceTier{
			AboveInputTokens:           t.Tier.Size,
			InputPricePerToken:         perToken(t.Input),
			OutputPricePerToken:        perToken(t.Output),
			CacheReadPricePerToken:     perToken(t.CacheRead),
			CacheCreationPricePerToken: perToken(t.CacheWrite),
		})
	}
	sort.Slice(p.ContextTiers, func(i, j int) bool {
		return p.ContextTiers[i].AboveInputTokens < p.ContextTiers[j].AboveInputTokens
	})
	return p
}

// loadModelsDev 解析并整体替换内存索引；解析失败或没有原厂价格时保留旧索引。
func (c *PricingCatalog) loadModelsDev(body []byte) (map[string]modelsDevProvider, error) {
	providers, err := trimModelsDev(body)
	if err != nil {
		return nil, err
	}
	index := buildModelsDevIndex(providers)
	c.mu.Lock()
	c.modelsDev = index
	c.mu.Unlock()
	return providers, nil
}

func (c *PricingCatalog) modelsDevCachePath() string {
	return filepath.Join(c.cfg.DataDir, modelsDevCacheFile)
}

func (c *PricingCatalog) modelsDevETagPath() string {
	return filepath.Join(c.cfg.DataDir, modelsDevETagFile)
}

// loadModelsDevCached 读取上次同步落盘的裁剪数据与 ETag。
func (c *PricingCatalog) loadModelsDevCached() error {
	body, err := os.ReadFile(c.modelsDevCachePath())
	if err != nil {
		return err
	}
	if _, err := c.loadModelsDev(body); err != nil {
		return fmt.Errorf("parse cached models.dev prices: %w", err)
	}
	if etag, err := os.ReadFile(c.modelsDevETagPath()); err == nil {
		c.mu.Lock()
		c.modelsDevETag = strings.TrimSpace(string(etag))
		c.mu.Unlock()
	}
	return nil
}

// syncModelsDev 条件请求 models.dev：304 不动；200 解析成功后热替换并落盘裁剪数据。
func (c *PricingCatalog) syncModelsDev(parent context.Context) error {
	c.runMu.Lock()
	cfg, client := c.cfg, c.client
	c.runMu.Unlock()
	if !cfg.Enabled || strings.TrimSpace(cfg.ModelsDevURL) == "" || client == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.ModelsDevURL, nil)
	if err != nil {
		return err
	}
	c.mu.RLock()
	etag := c.modelsDevETag
	c.mu.RUnlock()
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return nil
	case http.StatusOK:
	default:
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsDevMaxBytes+1))
	if err != nil {
		return err
	}
	if len(body) > modelsDevMaxBytes {
		return fmt.Errorf("response exceeds %d bytes", modelsDevMaxBytes)
	}
	providers, err := c.loadModelsDev(body)
	if err != nil {
		return fmt.Errorf("parse models.dev: %w", err)
	}
	newETag := strings.TrimSpace(resp.Header.Get("ETag"))
	c.mu.Lock()
	c.modelsDevETag = newETag
	c.mu.Unlock()

	trimmed, err := json.Marshal(providers)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return fmt.Errorf("create pricing cache directory: %w", err)
	}
	if err := os.WriteFile(c.modelsDevCachePath(), trimmed, 0o644); err != nil {
		return fmt.Errorf("write models.dev cache: %w", err)
	}
	if err := os.WriteFile(c.modelsDevETagPath(), []byte(newETag+"\n"), 0o644); err != nil {
		return fmt.Errorf("write models.dev etag: %w", err)
	}
	return nil
}

// lookupModelsDev 调用方须持有 c.mu 读锁。
func (c *PricingCatalog) lookupModelsDev(variants []string) (ModelPricing, bool) {
	for _, v := range variants {
		if p, ok := c.modelsDev[v]; ok && p.HasTokenPrice() {
			return p, true
		}
	}
	return ModelPricing{}, false
}

// fillMissingPricing 以 models.dev 记录为主，只用 LiteLLM 补它没有的字段
// （priority 价、1h 缓存写、图片 token 价；以及 models.dev 缺失的缓存读写价）。
func fillMissingPricing(primary, extra ModelPricing) ModelPricing {
	filled := false
	fill := func(dst *float64, src float64) {
		if *dst == 0 && src > 0 {
			*dst = src
			filled = true
		}
	}
	fill(&primary.InputPricePerTokenPriority, extra.InputPricePerTokenPriority)
	fill(&primary.OutputPricePerTokenPriority, extra.OutputPricePerTokenPriority)
	fill(&primary.CacheCreationPricePerTokenPriority, extra.CacheCreationPricePerTokenPriority)
	fill(&primary.CacheReadPricePerTokenPriority, extra.CacheReadPricePerTokenPriority)
	fill(&primary.CacheCreationPricePerToken, extra.CacheCreationPricePerToken)
	fill(&primary.CacheCreation1hPricePerToken, extra.CacheCreation1hPricePerToken)
	fill(&primary.CacheReadPricePerToken, extra.CacheReadPricePerToken)
	fill(&primary.ImageInputPricePerToken, extra.ImageInputPricePerToken)
	fill(&primary.ImageOutputPricePerToken, extra.ImageOutputPricePerToken)
	if len(primary.ContextTiers) == 0 && primary.LongContextInputThreshold == 0 && extra.LongContextInputThreshold > 0 {
		primary.LongContextInputThreshold = extra.LongContextInputThreshold
		primary.LongContextInputMultiplier = extra.LongContextInputMultiplier
		primary.LongContextOutputMultiplier = extra.LongContextOutputMultiplier
		filled = true
	}
	if filled {
		primary.Source += "+" + PriceSourceLiteLLM
	}
	return primary
}
