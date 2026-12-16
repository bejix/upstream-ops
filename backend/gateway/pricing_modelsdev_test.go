package gateway

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bejix/upstream-ops/backend/config"
)

func approx(a, b float64) bool { return math.Abs(a-b) <= 1e-12*math.Max(1, math.Abs(b)) }

func TestEmbeddedModelsDevSnapshotFirstPartyOnly(t *testing.T) {
	providers, err := trimModelsDev(modelsDevSnapshotJSON)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{}
	for _, p := range modelsDevFirstPartyProviders {
		allowed[p] = true
	}
	total := 0
	for id, p := range providers {
		if !allowed[id] {
			t.Fatalf("unexpected provider %s", id)
		}
		total += len(p.Models)
	}
	if total < 150 {
		t.Fatalf("snapshot models = %d, want first-party coverage", total)
	}
}

func TestResolvePrefersModelsDev(t *testing.T) {
	cat := NewPricingCatalog(nil)
	cases := []struct {
		model, source string
		input, output float64
	}{
		{"gpt-5.4", "models.dev:openai/gpt-5.4", 2.5e-6, 15e-6},
		{"openai/gpt-5.4", "models.dev:openai/gpt-5.4", 2.5e-6, 15e-6},
		{"deepseek-v4-pro", "models.dev:deepseek/deepseek-v4-pro", 0.66e-6, 1.98e-6},
		{"claude-sonnet-4.6", "models.dev:anthropic/claude-sonnet-4-6", 3e-6, 15e-6},
		{"claude-sonnet-4-6-20260101", "models.dev:anthropic/claude-sonnet-4-6", 3e-6, 15e-6},
		{"grok-4.5-latest", "models.dev:xai/grok-4.5", 2e-6, 6e-6},
		// 原厂优先于 alibaba 的转售价
		{"kimi-k3.1-pro", "models.dev:moonshotai/kimi-k3.1-pro", 2e-6, 10e-6},
	}
	for _, tc := range cases {
		p := cat.Resolve(tc.model)
		if !strings.HasPrefix(p.Source, tc.source) || !approx(p.InputPricePerToken, tc.input) || !approx(p.OutputPricePerToken, tc.output) {
			t.Errorf("%s: source=%q in=%g out=%g", tc.model, p.Source, p.InputPricePerToken, p.OutputPricePerToken)
		}
	}
}

func TestResolveFillsMissingFieldsFromLiteLLM(t *testing.T) {
	cat := NewPricingCatalog(nil)
	cat.defaults = map[string]ModelPricing{
		"md-model":  {ModelName: "md-model", Source: PriceSourceLiteLLM, BillingMode: BillingModeToken, InputPricePerToken: 9e-6, OutputPricePerToken: 9e-6, InputPricePerTokenPriority: 5e-6, CacheCreation1hPricePerToken: 6e-6},
		"img-model": {ModelName: "img-model", Source: PriceSourceLiteLLM, BillingMode: BillingModeImage, OutputPricePerImage: 0.04},
	}
	cat.modelsDev = map[string]ModelPricing{
		"md-model":  {ModelName: "md-model", Source: "models.dev:openai/md-model", BillingMode: BillingModeToken, InputPricePerToken: 1e-6, OutputPricePerToken: 2e-6, CacheCreationPricePerToken: 3e-6},
		"img-model": {ModelName: "img-model", Source: "models.dev:openai/img-model", BillingMode: BillingModeToken, InputPricePerToken: 1e-6, OutputPricePerToken: 1e-6},
	}
	p := cat.Resolve("md-model")
	if p.InputPricePerToken != 1e-6 || p.OutputPricePerToken != 2e-6 || p.CacheCreationPricePerToken != 3e-6 {
		t.Fatalf("models.dev fields must win: %+v", p)
	}
	if p.InputPricePerTokenPriority != 5e-6 || p.CacheCreation1hPricePerToken != 6e-6 || p.Source != "models.dev:openai/md-model+litellm" {
		t.Fatalf("missing fields must be filled from litellm: %+v", p)
	}
	if img := cat.Resolve("img-model"); img.BillingMode != BillingModeImage || img.Source != PriceSourceLiteLLM {
		t.Fatalf("image billing must stay on litellm: %+v", img)
	}
}

func TestModelNameVariants(t *testing.T) {
	got := modelNameVariants("Anthropic/Claude-Opus-4-5-20251101-thinking")
	for _, want := range []string{"anthropic/claude-opus-4-5-20251101-thinking", "claude-opus-4-5-20251101-thinking", "claude-opus-4-5", "claude-opus-4.5"} {
		if !slices.Contains(got, want) {
			t.Fatalf("variants %v missing %q", got, want)
		}
	}
	if got[0] != "anthropic/claude-opus-4-5-20251101-thinking" {
		t.Fatalf("exact name must come first: %v", got)
	}
	if v := modelNameVariants("gpt-4o-2024-08-06"); !slices.Contains(v, "gpt-4o") {
		t.Fatalf("dashed date not stripped: %v", v)
	}
}

func TestCostContextTiers(t *testing.T) {
	p := ModelPricing{
		InputPricePerToken: 2e-6, OutputPricePerToken: 6e-6, CacheReadPricePerToken: 0.2e-6,
		ContextTiers: []ContextPriceTier{
			{AboveInputTokens: 100, InputPricePerToken: 4e-6, OutputPricePerToken: 9e-6},
			{AboveInputTokens: 200, InputPricePerToken: 6e-6, OutputPricePerToken: 12e-6, CacheReadPricePerToken: 1e-6},
		},
	}
	below := CalculateCost(p, UsageTokens{InputTokens: 100, OutputTokens: 10}, 1, 1)
	if !approx(below.InputCost, 100*2e-6) || !approx(below.OutputCost, 10*6e-6) {
		t.Fatalf("at threshold must use base price: %+v", below)
	}
	mid := CalculateCost(p, UsageTokens{InputTokens: 101, OutputTokens: 10, CacheReadTokens: 10}, 1, 1)
	// cache_read 未给档价：按输入同比例 ×2
	if !approx(mid.InputCost, 101*4e-6) || !approx(mid.OutputCost, 10*9e-6) || !approx(mid.CacheReadCost, 10*0.4e-6) {
		t.Fatalf("tier 1: %+v", mid)
	}
	// 缓存 token 计入上下文：150 + 100 > 200 → 第 2 档
	high := CalculateCost(p, UsageTokens{InputTokens: 150, CacheReadTokens: 100, OutputTokens: 1}, 1, 1)
	if !approx(high.InputCost, 150*6e-6) || !approx(high.CacheReadCost, 100*1e-6) || !approx(high.InputPrice, 6e-6) {
		t.Fatalf("tier 2: %+v", high)
	}
}

func TestCostReasoningPrice(t *testing.T) {
	p := ModelPricing{InputPricePerToken: 2e-6, OutputPricePerToken: 8e-6, ReasoningPricePerToken: 3e-6}
	c := CalculateCost(p, UsageTokens{OutputTokens: 100, ReasoningTokens: 40}, 1, 1)
	if !approx(c.OutputCost, 60*8e-6+40*3e-6) {
		t.Fatalf("output cost = %g", c.OutputCost)
	}
	same := ModelPricing{OutputPricePerToken: 8e-6, ReasoningPricePerToken: 8e-6}
	if c := CalculateCost(same, UsageTokens{OutputTokens: 100, ReasoningTokens: 40}, 1, 1); !approx(c.OutputCost, 100*8e-6) {
		t.Fatalf("equal reasoning price must not split: %g", c.OutputCost)
	}
}

func TestCostOpenAICacheWriteTTL(t *testing.T) {
	p := ModelPricing{InputPricePerToken: 1e-6, CacheCreationPricePerToken: 1.25e-6, CacheCreation12hPricePerToken: 2e-6}
	c := CalculateCost(p, UsageTokens{CacheCreationTokens: 100, CacheCreation30mTokens: 60, CacheCreation12hTokens: 40}, 1, 1)
	if !approx(c.CacheCreationCost, 60*1.25e-6+40*2e-6) {
		t.Fatalf("ttl cost = %g", c.CacheCreationCost)
	}
	// 拆分与总量不一致：退回总量 × 普通写入价
	bad := CalculateCost(p, UsageTokens{CacheCreationTokens: 100, CacheCreation30mTokens: 10, CacheCreation12hTokens: 40}, 1, 1)
	if !approx(bad.CacheCreationCost, 100*1.25e-6) {
		t.Fatalf("inconsistent breakdown cost = %g", bad.CacheCreationCost)
	}
	// 没有 12h 专属价：按普通写入价
	noLong := ModelPricing{CacheCreationPricePerToken: 1.25e-6}
	if c := CalculateCost(noLong, UsageTokens{CacheCreationTokens: 100, CacheCreation12hTokens: 100}, 1, 1); !approx(c.CacheCreationCost, 100*1.25e-6) {
		t.Fatalf("no 12h price cost = %g", c.CacheCreationCost)
	}
}

func TestCostReasoningEffortMultiplier(t *testing.T) {
	p := ModelPricing{InputPricePerToken: 1e-6, OutputPricePerToken: 2e-6, ReasoningEffortMultipliers: map[string]float64{"high": 1.5}}
	tokens := UsageTokens{InputTokens: 100, OutputTokens: 100}
	high := CalculateCostWithBillingInput(p, tokens, 1, 2, "", BillingInput{ReasoningEffort: "HIGH"})
	if !approx(high.TotalCost, 1.5*(100e-6+200e-6)) || !approx(high.ActualCost, high.TotalCost*2) || high.ReasoningEffortMultiplier != 1.5 {
		t.Fatalf("high = %+v", high)
	}
	low := CalculateCostWithBillingInput(p, tokens, 1, 1, "", BillingInput{ReasoningEffort: "low"})
	if !approx(low.TotalCost, 300e-6) || low.ReasoningEffortMultiplier != 1 {
		t.Fatalf("unconfigured effort must be 1x: %+v", low)
	}
	if _, err := ParseReasoningEffortMultipliers(`{"high":0}`); err == nil {
		t.Fatal("non-positive multiplier must be rejected")
	}
	if m, err := ParseReasoningEffortMultipliers(`{" High ":1.2}`); err != nil || !reflect.DeepEqual(m, map[string]float64{"high": 1.2}) {
		t.Fatalf("m=%v err=%v", m, err)
	}
}

func TestParseUsageOpenAICacheWriteTTL(t *testing.T) {
	u := map[string]any{
		"input_tokens": float64(500),
		"input_tokens_details": map[string]any{
			"cache_write_tokens":         float64(100),
			"cache_write_tokens_details": map[string]any{"ttl_30m_tokens": float64(70), "ttl_12h_tokens": float64(30)},
		},
	}
	if a, b := openAICacheCreationTTLTokensFromUsage(u, 100); a != 70 || b != 30 {
		t.Fatalf("ttl = %d/%d", a, b)
	}
	if a, b := openAICacheCreationTTLTokensFromUsage(u, 120); a != 0 || b != 0 {
		t.Fatalf("mismatched aggregate must be ignored: %d/%d", a, b)
	}
}

const testModelsDevBody = `{"openai":{"models":{"sync-model":{"cost":{"input":1,"output":2}}}},"resale":{"models":{"sync-model":{"cost":{"input":0.1,"output":0.1}}}}}`

func TestSyncModelsDevConditionalRequest(t *testing.T) {
	var hits, notModified atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("If-None-Match") == `"v1"` {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(testModelsDevBody))
	}))
	defer srv.Close()

	dir := t.TempDir()
	cat := NewPricingCatalog(nil)
	cat.cfg = config.PricingConfig{Enabled: true, ModelsDevURL: srv.URL, DataDir: dir}
	cat.client = srv.Client()
	if err := cat.syncModelsDev(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p := cat.Resolve("sync-model"); p.InputPricePerToken != 1e-6 || p.Source != "models.dev:openai/sync-model" {
		t.Fatalf("synced price = %+v", p)
	}
	// 索引整体替换：新数据里没有 gpt-5.4，回落到 LiteLLM
	if p := cat.Resolve("gpt-5.4"); strings.HasPrefix(p.Source, PriceSourceModelsDev) {
		t.Fatalf("index must be replaced as a whole: %+v", p)
	}
	cached, err := os.ReadFile(filepath.Join(dir, modelsDevCacheFile))
	if err != nil || strings.Contains(string(cached), "resale") {
		t.Fatalf("cache must hold trimmed first-party data: %s err=%v", cached, err)
	}
	if err := cat.syncModelsDev(context.Background()); err != nil || notModified.Load() != 1 {
		t.Fatalf("second sync err=%v notModified=%d", err, notModified.Load())
	}

	// 重启：从落盘缓存与 ETag 恢复
	restarted := NewPricingCatalog(nil)
	restarted.cfg = cat.cfg
	if err := restarted.loadModelsDevCached(); err != nil {
		t.Fatal(err)
	}
	if restarted.modelsDevETag != `"v1"` || restarted.Resolve("sync-model").InputPricePerToken != 1e-6 {
		t.Fatalf("restored etag=%q", restarted.modelsDevETag)
	}
}

func TestSyncModelsDevKeepsIndexOnBadBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"resale":{"models":{}}}`))
	}))
	defer srv.Close()
	cat := NewPricingCatalog(nil)
	cat.cfg = config.PricingConfig{Enabled: true, ModelsDevURL: srv.URL, DataDir: t.TempDir()}
	cat.client = srv.Client()
	if err := cat.syncModelsDev(context.Background()); err == nil {
		t.Fatal("expected parse error")
	}
	if p := cat.Resolve("gpt-5.4"); p.Source != "models.dev:openai/gpt-5.4" && !strings.HasPrefix(p.Source, "models.dev:openai/gpt-5.4+") {
		t.Fatalf("embedded index must survive a bad body: %+v", p)
	}
}

func TestPricingStopCancelsModelsDevDownload(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	notFound := httptest.NewServer(http.NotFoundHandler())
	defer notFound.Close()
	cat := NewPricingCatalog(nil)
	cat.Start(config.PricingConfig{
		Enabled: true, RemoteURL: notFound.URL, HashURL: notFound.URL, ModelsDevURL: srv.URL,
		DataDir: t.TempDir(), FallbackFile: filepath.Join(t.TempDir(), "none.json"),
	}, nil)
	// 等后台 goroutine 发出请求后再 Stop
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	cat.Stop()
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Stop waited %s for the in-flight download", elapsed)
	}
}
