// 上游模型目录（Sub2API）。
//
// 数据源按优先级：
//  1. GET /api/v1/model-plaza（v0.1.168+，站长开启 model_plaza_enabled）：直接给出 groups[].models[]；
//     开了 model_plaza_require_auth 时需要带会话。
//  2. GET /api/v1/channels/available（站长开启 available_channels_enabled，需登录）：
//     渠道 → 平台分区 {groups, supported_models}，分区内的分组都能用该分区的模型。
//  3. 两个开关都关：降级提示，不再猜测映射。
//
// 价格：pricing.*_price 是每 token 美元价，未乘分组倍率（实付 = 价格 × 分组倍率）。
package sub2api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/bejix/upstream-ops/backend/connector"
)

type sub2CatalogSettings struct {
	ModelPlazaEnabled        bool `json:"model_plaza_enabled"`
	ModelPlazaRequireAuth    bool `json:"model_plaza_require_auth"`
	AvailableChannelsEnabled bool `json:"available_channels_enabled"`
}

type sub2CatalogPricing struct {
	BillingMode     string   `json:"billing_mode"`
	InputPrice      *float64 `json:"input_price"`
	OutputPrice     *float64 `json:"output_price"`
	CacheWritePrice *float64 `json:"cache_write_price"`
	CacheReadPrice  *float64 `json:"cache_read_price"`
	PerRequestPrice *float64 `json:"per_request_price"`
	Intervals       []any    `json:"intervals"`
}

type sub2CatalogModel struct {
	Name     string              `json:"name"`
	Platform string              `json:"platform"`
	Pricing  *sub2CatalogPricing `json:"pricing"`
}

type sub2CatalogGroup struct {
	ID                 int64              `json:"id"`
	Name               string             `json:"name"`
	Description        string             `json:"description"`
	Platform           string             `json:"platform"`
	RateMultiplier     float64            `json:"rate_multiplier"`
	UserRateMultiplier *float64           `json:"user_rate_multiplier"`
	Models             []sub2CatalogModel `json:"models"`
}

type sub2PlazaResponse struct {
	Groups []sub2CatalogGroup `json:"groups"`
}

type sub2AvailableChannel struct {
	Platforms []struct {
		Groups          []sub2CatalogGroup `json:"groups"`
		SupportedModels []sub2CatalogModel `json:"supported_models"`
	} `json:"platforms"`
}

const sub2CatalogPriceNote = "模型价格为上游标价（美元 / 百万 token），未乘分组倍率；实付 = 标价 × 分组倍率"

// GetCatalog 拉取 Sub2API 分组模型目录。
func (c *Client) GetCatalog(ctx context.Context, ch *connector.Channel, session *connector.AuthSession) (*connector.Catalog, error) {
	site := strings.TrimRight(ch.SiteURL, "/")
	failed := func(err error) (*connector.Catalog, error) {
		return &connector.Catalog{
			Capability:     connector.CatalogCapabilityGroupModels,
			Degrade:        connector.CatalogDegradeFetchFailed,
			DegradeMessage: err.Error(),
		}, err
	}

	body, err := c.getJSON(ctx, site+"/api/v1/settings/public", nil)
	if err != nil {
		return failed(fmt.Errorf("sub2api public settings: %w", err))
	}
	var settings sub2CatalogSettings
	if err := json.Unmarshal(body, &settings); err != nil {
		return failed(fmt.Errorf("sub2api public settings decode: %w", err))
	}

	if settings.ModelPlazaEnabled {
		if settings.ModelPlazaRequireAuth && session == nil {
			return failed(fmt.Errorf("sub2api model plaza: 站点要求登录后才能查看模型广场"))
		}
		// 带会话时上游会按账号返回专属分组和个人倍率。
		body, err := c.getJSON(ctx, site+"/api/v1/model-plaza", session)
		if err != nil {
			return failed(fmt.Errorf("sub2api model plaza: %w", err))
		}
		var plaza sub2PlazaResponse
		if err := json.Unmarshal(body, &plaza); err != nil {
			return failed(fmt.Errorf("sub2api model plaza decode: %w", err))
		}
		b := newSub2CatalogBuilder()
		for _, g := range plaza.Groups {
			b.add(g, g.Models)
		}
		return b.catalog("数据来自上游模型广场"), nil
	}

	if settings.AvailableChannelsEnabled && session != nil {
		body, err := c.getJSON(ctx, site+"/api/v1/channels/available", session)
		if err != nil {
			return failed(fmt.Errorf("sub2api available channels: %w", err))
		}
		var channels []sub2AvailableChannel
		if err := json.Unmarshal(body, &channels); err != nil {
			return failed(fmt.Errorf("sub2api available channels decode: %w", err))
		}
		b := newSub2CatalogBuilder()
		for _, channel := range channels {
			for _, section := range channel.Platforms {
				for _, g := range section.Groups {
					b.add(g, section.SupportedModels)
				}
			}
		}
		return b.catalog("数据来自上游可用渠道"), nil
	}

	return &connector.Catalog{
		Capability: connector.CatalogCapabilityPlatformPool,
		Degrade:    connector.CatalogDegradeNoPricingAPI,
		DegradeMessage: "该 Sub2API 站点没有开启「模型广场」或「可用渠道」，无法列出分组内模型；" +
			"需要站长在系统设置中打开其中一项（模型广场需 v0.1.168 及以上）",
	}, nil
}

// sub2CatalogBuilder 把「分组 → 模型」合并成 Catalog：同名模型合并分组，同 ID 分组去重（composite 分组会出现在多个平台）。
type sub2CatalogBuilder struct {
	groups      map[int64]*connector.CatalogGroup
	groupModels map[int64]map[string]struct{}
	models      map[string]*connector.CatalogModel
}

func newSub2CatalogBuilder() *sub2CatalogBuilder {
	return &sub2CatalogBuilder{
		groups:      map[int64]*connector.CatalogGroup{},
		groupModels: map[int64]map[string]struct{}{},
		models:      map[string]*connector.CatalogModel{},
	}
}

func (b *sub2CatalogBuilder) add(g sub2CatalogGroup, models []sub2CatalogModel) {
	if strings.TrimSpace(g.Name) == "" {
		return
	}
	group, ok := b.groups[g.ID]
	if !ok {
		id := g.ID
		ratio := g.RateMultiplier
		if g.UserRateMultiplier != nil {
			ratio = *g.UserRateMultiplier
		}
		group = &connector.CatalogGroup{
			Name:        g.Name,
			RemoteID:    &id,
			Description: g.Description,
			Ratio:       ratio,
			HasRatio:    true,
			Authorized:  true,
			Platform:    g.Platform,
		}
		b.groups[g.ID] = group
		b.groupModels[g.ID] = map[string]struct{}{}
	}
	for _, m := range models {
		name := strings.TrimSpace(m.Name)
		if name == "" {
			continue
		}
		if _, seen := b.groupModels[g.ID][name]; seen {
			continue
		}
		b.groupModels[g.ID][name] = struct{}{}
		model, ok := b.models[name]
		if !ok {
			model = sub2CatalogModelOf(name, m)
			b.models[name] = model
		}
		model.Groups = append(model.Groups, g.Name)
	}
}

func (b *sub2CatalogBuilder) catalog(source string) *connector.Catalog {
	cat := &connector.Catalog{
		Capability: connector.CatalogCapabilityGroupModels,
		Groups:     make([]connector.CatalogGroup, 0, len(b.groups)),
		Models:     make([]connector.CatalogModel, 0, len(b.models)),
		Notes:      []string{source, sub2CatalogPriceNote},
	}
	for id, g := range b.groups {
		g.ModelCount = len(b.groupModels[id])
		cat.Groups = append(cat.Groups, *g)
	}
	sort.Slice(cat.Groups, func(i, j int) bool { return cat.Groups[i].Name < cat.Groups[j].Name })
	for _, m := range b.models {
		sort.Strings(m.Groups)
		cat.Models = append(cat.Models, *m)
	}
	sort.Slice(cat.Models, func(i, j int) bool { return cat.Models[i].Name < cat.Models[j].Name })
	return cat
}

func sub2CatalogModelOf(name string, m sub2CatalogModel) *connector.CatalogModel {
	model := &connector.CatalogModel{Name: name, Vendor: m.Platform}
	p := m.Pricing
	if p == nil {
		return model
	}
	model.BillingMode = "price"
	if p.PerRequestPrice != nil && *p.PerRequestPrice > 0 {
		model.BillingBrief = "按次 $" + sub2FormatPrice(*p.PerRequestPrice)
		return model
	}
	var parts []string
	for _, item := range []struct {
		label string
		price *float64
	}{{"入", p.InputPrice}, {"出", p.OutputPrice}, {"缓存读", p.CacheReadPrice}, {"缓存写", p.CacheWritePrice}} {
		if item.price != nil {
			parts = append(parts, item.label+" $"+sub2FormatPrice(*item.price*1e6))
		}
	}
	if len(parts) == 0 {
		model.BillingMode = ""
		return model
	}
	model.BillingBrief = strings.Join(parts, " · ") + " /M"
	if len(p.Intervals) > 0 {
		model.BillingBrief += "（长上下文分档）"
	}
	return model
}

// sub2FormatPrice 去掉 3e-6*1e6=2.9999999999999996 这类浮点噪声，最多保留 6 位小数。
func sub2FormatPrice(v float64) string {
	return strconv.FormatFloat(math.Round(v*1e6)/1e6, 'f', -1, 64)
}
