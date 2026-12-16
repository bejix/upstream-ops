// 数据面：公开 HTTP 端点（models / count_tokens / gemini 等）。
package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bejix/upstream-ops/backend/connector"
	"github.com/bejix/upstream-ops/backend/gateway/protocol"
	"github.com/bejix/upstream-ops/backend/storage"
	"github.com/gin-gonic/gin"
)

// HandleModels 返回 OpenAI 风格模型列表。
func (rt *Runtime) HandleModels(c *gin.Context) {
	_ = rt.ensureGatewayRequestID(c)
	auth, err := rt.Authenticate(c)
	if err != nil {
		rt.writeAuthError(c, protocolOpenAI, err.Error())
		return
	}
	key, group := auth.Key, auth.Group
	_ = rt.Keys.TouchLastUsed(key.ID, time.Now())

	_, payload, err := rt.groupModels(c.Request.Context(), group)
	if err != nil {
		rt.writeGatewayError(c, protocolOpenAI, http.StatusInternalServerError, "api_error", err.Error())
		return
	}
	c.Data(http.StatusOK, "application/json", payload)
}

// groupModels 组可见的模型 ID（按 models_mode 聚合）与 OpenAI 列表 JSON，带组级缓存。
// /v1/models 与 Gemini /v1beta/models 共用。
func (rt *Runtime) groupModels(ctx context.Context, group *storage.GatewayGroup) ([]string, []byte, error) {
	rt.modelsCacheMu.Lock()
	if ent, ok := rt.modelsCache[group.ID]; ok && time.Since(ent.at) < rt.gatewayRuntime().ModelsCacheTTL() {
		rt.modelsCacheMu.Unlock()
		ids := ent.ids
		if ids == nil {
			ids = modelIDsFromOpenAIList(ent.body)
		}
		return ids, ent.body, nil
	}
	rt.modelsCacheMu.Unlock()

	type modelObj struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	seen := map[string]struct{}{}
	data := make([]modelObj, 0)
	ids := make([]string, 0)
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
		data = append(data, modelObj{
			ID:      id,
			Object:  "model",
			Created: time.Now().Unix(),
			OwnedBy: "upstream-ops",
		})
	}

	mode := group.ModelsMode
	if mode == "" {
		mode = storage.GatewayModelsModeAuto
	}
	stored := rt.ParseModelsJSON(group.ModelsJSON)

	if mode == storage.GatewayModelsModeManual {
		for _, it := range stored {
			add(it.ID)
		}
	} else {
		// auto / hybrid: live aggregate
		routes, err := rt.Routes.ListByGroupID(group.ID)
		if err != nil {
			return nil, nil, err
		}
		groupsByChannel := rt.loadGroupsByChannel(ctx, routes)
		candidates := SortRoutes(routes, groupsByChannel, group.RateSortDirection, time.Now(), nil)
		groupMapping := ParseModelMapping(group.ModelMappingJSON)

		for _, cand := range candidates {
			route := cand.Route
			// 与 pullRouteModels / 转发一致：监控渠道与直连 provider 都走 resolveUpstreamTarget。
			// 旧逻辑只 FindByID(SourceChannelID)，直连路由 channel_id=0 会被整段跳过 → /v1/models 空列表。
			target, err := rt.resolveUpstreamTarget(&route)
			if err != nil {
				continue
			}
			ch := target.Channel
			if ch == nil {
				label := ""
				if target.Provider != nil {
					label = target.Provider.Name
				}
				ch = &storage.Channel{
					Name:    label,
					SiteURL: target.BaseURL,
				}
			}
			// 拉模型：组+路由 UA，空则默认 UA（与模型测试一致；转发仍透传客户端）
			models, err := rt.fetchUpstreamModelsForProtocol(ctx, ch, target.APIKey, rt.resolveAdminUserAgent(group, &route), rt.routeUpstreamProtocol(&route, target))
			if err != nil {
				continue
			}
			routeMapping := ParseModelMapping(route.ModelMappingJSON)
			for _, m := range models {
				id := m
				for src, dst := range routeMapping {
					if dst == m && src != "*" {
						id = src
						break
					}
				}
				for src, dst := range groupMapping {
					if dst == m && src != "*" {
						id = src
						break
					}
				}
				add(id)
			}
		}
		if mode == storage.GatewayModelsModeHybrid {
			for _, it := range stored {
				if it.Source == "custom" {
					add(it.ID)
				}
			}
		}
	}

	payload, _ := json.Marshal(gin.H{"object": "list", "data": data})
	rt.modelsCacheMu.Lock()
	rt.modelsCache[group.ID] = modelsCacheEntry{at: time.Now(), body: payload, ids: ids}
	rt.modelsCacheMu.Unlock()
	return ids, payload, nil
}

// modelIDsFromOpenAIList 从缓存的 OpenAI 列表 JSON 取模型 ID。
func modelIDsFromOpenAIList(body []byte) []string {
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &parsed)
	ids := make([]string, 0, len(parsed.Data))
	for _, d := range parsed.Data {
		ids = append(ids, d.ID)
	}
	return ids
}

// fetchUpstreamModelsForProtocol 按路由上游协议拉模型：gemini 走 /v1beta/models，其它走 /v1/models。
func (rt *Runtime) fetchUpstreamModelsForProtocol(ctx context.Context, ch *storage.Channel, apiKey, userAgent, upstreamProtocol string) ([]string, error) {
	if upstreamProtocol == storage.GatewayUpstreamProtocolGemini {
		return rt.fetchGeminiUpstreamModels(ctx, ch, apiKey, userAgent)
	}
	return rt.fetchUpstreamModels(ctx, ch, apiKey, userAgent)
}

// fetchUpstreamModels 拉取上游 /v1/models。
// userAgent 为组+路由解析结果；空则回落默认 UA（无客户端可透传）。

func (rt *Runtime) fetchUpstreamModels(ctx context.Context, ch *storage.Channel, apiKey, userAgent string) ([]string, error) {
	client := rt.httpClientForChannel(ch)
	client.Timeout = 30 * time.Second
	url := strings.TrimRight(ch.SiteURL, "/") + "/v1/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build GET %s: %w", url, err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", withDefaultUserAgent(userAgent, rt.defaultUpstreamUserAgent()))
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("GET %s: read body: %w", url, err)
	}
	if resp.StatusCode >= 400 {
		// 保留 URL + 状态码 + 上游 body 摘要，便于模型同步结果页排查（如 base_url 多写/少写 /v1）
		return nil, fmt.Errorf("GET %s: %w", url, connector.HTTPStatusError(resp.StatusCode, body))
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		snippet := rt.extractUpstreamErrorSnippet(body)
		if snippet == "" {
			snippet = rt.truncateRunes(string(body), 200)
		}
		if snippet == "" {
			return nil, fmt.Errorf("GET %s: HTTP %d invalid models JSON: %w", url, resp.StatusCode, err)
		}
		return nil, fmt.Errorf("GET %s: HTTP %d invalid models JSON (%v): %s", url, resp.StatusCode, err, snippet)
	}
	out := make([]string, 0, len(parsed.Data))
	for _, d := range parsed.Data {
		if strings.TrimSpace(d.ID) != "" {
			out = append(out, d.ID)
		}
	}
	return out, nil
}

// HandleCountTokens POST /v1/messages/count_tokens
// 对齐 sub2api：优先透传上游；失败则本地粗估。

func (rt *Runtime) HandleCountTokens(c *gin.Context) {
	_ = rt.ensureGatewayRequestID(c)
	auth, err := rt.Authenticate(c)
	if err != nil {
		rt.writeAuthError(c, protocolAnthropic, err.Error())
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		rt.writeGatewayError(c, protocolAnthropic, http.StatusBadRequest, "invalid_request_error", "failed to read body")
		return
	}
	body, err = rt.applySystemPrompt(auth.Group, auth.Key, "/v1/messages/count_tokens", protocol.KindAnthropic, body)
	if err != nil {
		rt.writeGatewayError(c, protocolAnthropic, http.StatusBadRequest, "invalid_request_error", "system prompt injection failed: "+err.Error())
		return
	}
	// 尝试转发到第一条可用路由的 /v1/messages/count_tokens
	routes, _ := rt.Routes.ListByGroupID(auth.Group.ID)
	groupsByChannel := rt.loadGroupsByChannel(c.Request.Context(), routes)
	cands := SortRoutes(routes, groupsByChannel, auth.Group.RateSortDirection, time.Now(), nil)
	for _, cand := range cands {
		route := cand.Route
		target, rerr := rt.resolveUpstreamTarget(&route)
		if rerr != nil {
			continue
		}
		rt.applyRouteUserAgent(target, auth.Group, &route)
		status, _, respBody, _, ferr := rt.forwardOnce(
			c.Request.Context(), c, target, "/v1/messages/count_tokens",
			http.MethodPost, c.Request.Header, body, false, protocol.KindAnthropic, 0,
		)
		if ferr == nil && status >= 200 && status < 300 && len(respBody) > 0 {
			c.Data(status, "application/json", respBody)
			return
		}
	}
	// 本地粗估（字符/4）
	inputTokens := rt.estimateTokenCount(body)
	c.JSON(http.StatusOK, gin.H{
		"input_tokens": inputTokens,
		"type":         "message_count_tokens_result",
	})
}

// HandleUsage 用量相关端点。
func (rt *Runtime) HandleUsage(c *gin.Context) {
	_ = rt.ensureGatewayRequestID(c)
	auth, err := rt.Authenticate(c)
	if err != nil {
		rt.writeAuthError(c, protocolOpenAI, err.Error())
		return
	}
	if rt.Usage == nil {
		c.JSON(http.StatusOK, gin.H{"object": "list", "data": []any{}})
		return
	}
	page, err := rt.Usage.List(storage.GatewayUsageQuery{
		GatewayKeyID: auth.Key.ID,
		Page:         1,
		PageSize:     50,
	})
	if err != nil {
		rt.writeGatewayError(c, protocolOpenAI, http.StatusInternalServerError, "api_error", err.Error())
		return
	}
	stats, _ := rt.Usage.Stats(storage.GatewayUsageQuery{GatewayKeyID: auth.Key.ID})
	c.JSON(http.StatusOK, gin.H{
		"object": "usage",
		"key_id": auth.Key.ID,
		"stats":  stats,
		"recent": page.Items,
	})
}

// JSON / Header 中的网关请求 ID 字段（与使用记录 request_id 一致，便于排查）
const (
	ctxKeyUpstreamOpsRequestID  = "upstream_ops_request_id"
	headerUpstreamOpsRequestID  = "X-Upstream-Ops-Request-Id"
	jsonKeyUpstreamOpsRequestID = "upstream_ops_request_id"
)

// clientRequestIDHeaders 客户端请求相关 ID 头：原样透传到上游，网关不改写、不采纳为 usage.request_id。
var clientRequestIDHeaders = []string{
	"X-Request-Id",
	"X-Client-Request-Id",
	"X-Openai-Request-Id",
	"X-Correlation-Id",
	"Request-Id",
}

// copyClientRequestIDHeaders 把入站请求相关 ID 原样写到上游请求；不碰 X-Upstream-Ops-Request-Id。
