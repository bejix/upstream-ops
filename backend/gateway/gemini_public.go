// 数据面：Gemini /v1beta 端点（models / generateContent / streamGenerateContent / countTokens）。
package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bejix/upstream-ops/backend/connector"
	"github.com/bejix/upstream-ops/backend/gateway/protocol"
	"github.com/bejix/upstream-ops/backend/storage"
	"github.com/gin-gonic/gin"
)

const (
	geminiDefaultPageSize = 50
	geminiMaxPageSize     = 1000
)

// HandleGeminiModels GET /v1beta/models 与 /v1beta/models/{model}：始终返回 Gemini 格式。
// 列表与 /v1/models 同源（按组 models_mode 聚合）；带 pageSize 时分页，nextPageToken 为不透明游标。
func (rt *Runtime) HandleGeminiModels(c *gin.Context) {
	_ = rt.ensureGatewayRequestID(c)
	auth, err := rt.Authenticate(c)
	if err != nil {
		rt.writeAuthError(c, protocol.KindGemini, err.Error())
		return
	}
	_ = rt.Keys.TouchLastUsed(auth.Key.ID, time.Now())
	ids, _, err := rt.groupModels(c.Request.Context(), auth.Group)
	if err != nil {
		rt.writeGatewayError(c, protocol.KindGemini, http.StatusInternalServerError, "api_error", err.Error())
		return
	}

	if name := strings.Trim(c.Param("model"), "/"); name != "" {
		id := protocol.GeminiModelID(name)
		for _, m := range ids {
			if m == id {
				c.JSON(http.StatusOK, geminiModelObject(m))
				return
			}
		}
		rt.writeGatewayError(c, protocol.KindGemini, http.StatusNotFound, "not_found_error", fmt.Sprintf("model %q is not available for this key", id))
		return
	}

	start := 0
	if token := strings.TrimSpace(c.Query("pageToken")); token != "" {
		n, ok := decodeGeminiPageToken(token)
		if !ok || n > len(ids) {
			rt.writeGatewayError(c, protocol.KindGemini, http.StatusBadRequest, "invalid_request_error", "invalid pageToken")
			return
		}
		start = n
	}
	end := len(ids)
	// 不带 pageSize 时一次返回全部（多数兼容客户端不翻页）；带了则按 Gemini 规则：0 取默认 50，上限 1000
	if raw := strings.TrimSpace(c.Query("pageSize")); raw != "" {
		size, convErr := strconv.Atoi(raw)
		if convErr != nil || size < 0 {
			rt.writeGatewayError(c, protocol.KindGemini, http.StatusBadRequest, "invalid_request_error", "invalid pageSize")
			return
		}
		if size == 0 {
			size = geminiDefaultPageSize
		}
		if size > geminiMaxPageSize {
			size = geminiMaxPageSize
		}
		if start+size < end {
			end = start + size
		}
	}
	models := make([]gin.H, 0, end-start)
	for _, m := range ids[start:end] {
		models = append(models, geminiModelObject(m))
	}
	resp := gin.H{"models": models}
	if end < len(ids) {
		resp["nextPageToken"] = encodeGeminiPageToken(end)
	}
	c.JSON(http.StatusOK, resp)
}

func geminiModelObject(id string) gin.H {
	return gin.H{
		"name":                       "models/" + id,
		"baseModelId":                id,
		"version":                    "",
		"displayName":                id,
		"description":                id,
		"supportedGenerationMethods": []string{"generateContent", "streamGenerateContent", "countTokens"},
	}
}

func encodeGeminiPageToken(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte("offset:" + strconv.Itoa(offset)))
}

func decodeGeminiPageToken(token string) (int, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return 0, false
	}
	value, ok := strings.CutPrefix(string(raw), "offset:")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// splitGeminiModelAction /gemini-2.5-flash:generateContent → (gemini-2.5-flash, generateContent)。
func splitGeminiModelAction(action string) (model, method string) {
	action = strings.TrimPrefix(strings.TrimSpace(action), "/")
	if i := strings.LastIndex(action, ":"); i >= 0 {
		model, method = action[:i], action[i+1:]
	} else {
		model = action
	}
	return protocol.GeminiModelID(model), method
}

// HandleGeminiGenerate POST /v1beta/models/{model}:{method}
//   - generateContent / streamGenerateContent：URL 里的 model 与流式标志注入 body 后走标准转发（入站协议 gemini），
//     上游为 Chat / Responses / Anthropic 时以 Chat 为中转互转，上游为 gemini 时原生透传；
//     流式默认输出 Gemini JSON 数组，带 alt=sse 时输出 SSE。
//   - countTokens：优先转发 Gemini 上游，否则本地估算。
func (rt *Runtime) HandleGeminiGenerate(c *gin.Context) {
	_ = rt.ensureGatewayRequestID(c)
	model, method := splitGeminiModelAction(c.Param("modelAction"))
	if model == "" {
		rt.writeGatewayError(c, protocol.KindGemini, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	stream := false
	switch method {
	case "generateContent":
	case "streamGenerateContent":
		stream = true
	case "countTokens":
		rt.handleGeminiCountTokens(c, model)
		return
	default:
		rt.writeGatewayError(c, protocol.KindGemini, http.StatusNotFound, "not_found_error", fmt.Sprintf("unsupported method %q", method))
		return
	}

	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		rt.writeGatewayError(c, protocol.KindGemini, http.StatusBadRequest, "invalid_request_error", "failed to read body")
		return
	}
	body, err = injectGeminiTransportFields(body, model, stream)
	if err != nil {
		rt.writeGatewayError(c, protocol.KindGemini, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	c.Request.ContentLength = int64(len(body))

	if stream && !strings.EqualFold(strings.TrimSpace(c.Query("alt")), "sse") {
		w := newGeminiJSONArrayWriter(c.Writer)
		c.Writer = w
		defer w.finish()
	}
	rt.HandleForward(c, "/v1beta/models/"+model+":"+method, protocol.KindGemini)
}

// injectGeminiTransportFields 把 URL 上的 model 与 stream 写进 body，供通用转发链路（路由匹配、映射、计价）使用；
// 转发到 Gemini 上游前会再去掉。
func injectGeminiTransportFields(body []byte, model string, stream bool) ([]byte, error) {
	var obj map[string]json.RawMessage
	if len(bytes.TrimSpace(body)) == 0 {
		obj = map[string]json.RawMessage{}
	} else if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("request body must be a JSON object")
	}
	obj["model"], _ = json.Marshal(model)
	obj["stream"], _ = json.Marshal(stream)
	return json.Marshal(obj)
}

// handleGeminiCountTokens POST /v1beta/models/{model}:countTokens：
// 按路由顺序找显式配置为 gemini 的上游并转发 :countTokens；都不可用时本地粗估，返回 {"totalTokens":N}。
func (rt *Runtime) handleGeminiCountTokens(c *gin.Context, model string) {
	auth, err := rt.Authenticate(c)
	if err != nil {
		rt.writeAuthError(c, protocol.KindGemini, err.Error())
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		rt.writeGatewayError(c, protocol.KindGemini, http.StatusBadRequest, "invalid_request_error", "failed to read body")
		return
	}
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}")
	}
	var probe map[string]json.RawMessage
	if json.Unmarshal(body, &probe) != nil || probe == nil {
		rt.writeGatewayError(c, protocol.KindGemini, http.StatusBadRequest, "invalid_request_error", "request body must be a JSON object")
		return
	}
	path := "/v1beta/models/" + model + ":countTokens"
	body, err = rt.applySystemPrompt(auth.Group, auth.Key, path, protocol.KindGemini, body)
	if err != nil {
		rt.writeGatewayError(c, protocol.KindGemini, http.StatusBadRequest, "invalid_request_error", "system prompt injection failed: "+err.Error())
		return
	}
	_ = rt.Keys.TouchLastUsed(auth.Key.ID, time.Now())

	requestedModel, _ := protocol.ParseReasoningSuffix(model)
	routes, _ := rt.Routes.ListByGroupID(auth.Group.ID)
	groupsByChannel := rt.loadGroupsByChannel(c.Request.Context(), routes)
	groupMapping := ParseModelMapping(auth.Group.ModelMappingJSON)
	upstreamBody := protocol.StripGeminiTransportFields(body)
	for _, cand := range SortRoutes(routes, groupsByChannel, auth.Group.RateSortDirection, time.Now(), nil) {
		route := cand.Route
		target, rerr := rt.resolveUpstreamTarget(&route)
		if rerr != nil {
			continue
		}
		upstreamModel, _ := ResolveModel(requestedModel, ParseModelMapping(route.ModelMappingJSON), groupMapping)
		if upstreamModel == "" {
			upstreamModel = requestedModel
		}
		upstreamModel, _ = protocol.ParseReasoningSuffix(upstreamModel)
		if protocol.ResolveUpstream(rt.routeUpstreamProtocol(&route, target), protocol.KindGemini, upstreamModel) != protocol.KindGemini {
			continue
		}
		rt.applyRouteUserAgent(target, auth.Group, &route)
		upPath := "/v1beta/models/" + url.PathEscape(protocol.GeminiModelID(upstreamModel)) + ":countTokens"
		status, _, respBody, _, ferr := rt.forwardOnce(
			c.Request.Context(), c, target, upPath, http.MethodPost, c.Request.Header, upstreamBody, false, protocol.KindGemini, 0,
		)
		if ferr == nil && status >= 200 && status < 300 && len(respBody) > 0 {
			c.Data(status, "application/json", respBody)
			return
		}
	}
	n := estimateGeminiTokenCount(body)
	c.JSON(http.StatusOK, gin.H{
		"totalTokens": n,
		"promptTokensDetails": []gin.H{
			{"modality": "TEXT", "tokenCount": n},
		},
	})
}

// geminiImageTokens Gemini 对单张图片计 258 token（官方计数口径，用于本地估算）。
const geminiImageTokens = 258

// estimateGeminiTokenCount 本地粗估：文本约 4 字符 / token，图片按 258；
// 同时统计顶层 contents / systemInstruction 与 generateContentRequest 里的内容。
func estimateGeminiTokenCount(body []byte) int {
	var req map[string]any
	_ = json.Unmarshal(body, &req)
	var runes, media int
	var walkParts func(any)
	walkParts = func(raw any) {
		parts, _ := raw.([]any)
		for _, p := range parts {
			pm, _ := p.(map[string]any)
			if pm == nil {
				continue
			}
			if t, ok := pm["text"].(string); ok {
				runes += len([]rune(t))
			}
			for _, k := range []string{"inlineData", "inline_data", "fileData", "file_data"} {
				if _, ok := pm[k]; ok {
					media++
				}
			}
			for _, k := range []string{"functionCall", "functionResponse"} {
				if v, ok := pm[k]; ok {
					raw, _ := json.Marshal(v)
					runes += len(raw)
				}
			}
		}
	}
	collect := func(m map[string]any) {
		if m == nil {
			return
		}
		for _, k := range []string{"systemInstruction", "system_instruction"} {
			if sys, ok := m[k].(map[string]any); ok {
				walkParts(sys["parts"])
			}
		}
		switch contents := m["contents"].(type) {
		case []any:
			for _, c := range contents {
				if cm, ok := c.(map[string]any); ok {
					walkParts(cm["parts"])
				}
			}
		case map[string]any:
			walkParts(contents["parts"])
		}
		if tools, ok := m["tools"]; ok {
			raw, _ := json.Marshal(tools)
			runes += len(raw)
		}
	}
	collect(req)
	if inner, ok := req["generateContentRequest"].(map[string]any); ok {
		collect(inner)
	}
	tok := runes/4 + media*geminiImageTokens
	if tok < 1 {
		tok = 1
	}
	return tok
}

// fetchGeminiUpstreamModels 拉取 Gemini 上游 GET /v1beta/models（x-goog-api-key，跟随 nextPageToken），
// 只保留支持 generateContent 的模型，去掉 models/ 前缀。
func (rt *Runtime) fetchGeminiUpstreamModels(ctx context.Context, ch *storage.Channel, apiKey, userAgent string) ([]string, error) {
	client := rt.httpClientForChannel(ch)
	client.Timeout = 30 * time.Second
	base := strings.TrimRight(ch.SiteURL, "/") + "/v1beta/models"
	var out []string
	pageToken := ""
	for range 20 {
		q := url.Values{}
		q.Set("pageSize", strconv.Itoa(geminiMaxPageSize))
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		fullURL := base + "?" + q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
		if err != nil {
			return nil, fmt.Errorf("build GET %s: %w", base, err)
		}
		req.Header.Set("x-goog-api-key", apiKey)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", withDefaultUserAgent(userAgent, rt.defaultUpstreamUserAgent()))
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("GET %s: %w", base, err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("GET %s: read body: %w", base, err)
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("GET %s: %w", base, connector.HTTPStatusError(resp.StatusCode, body))
		}
		var parsed struct {
			Models []struct {
				Name                       string   `json:"name"`
				SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, fmt.Errorf("GET %s: HTTP %d invalid models JSON: %w", base, resp.StatusCode, err)
		}
		for _, m := range parsed.Models {
			id := protocol.GeminiModelID(m.Name)
			if id == "" || !geminiSupportsGenerate(m.SupportedGenerationMethods) {
				continue
			}
			out = append(out, id)
		}
		if parsed.NextPageToken == "" {
			break
		}
		pageToken = parsed.NextPageToken
	}
	return out, nil
}

func geminiSupportsGenerate(methods []string) bool {
	if len(methods) == 0 {
		return true
	}
	for _, m := range methods {
		if m == "generateContent" || m == "streamGenerateContent" {
			return true
		}
	}
	return false
}
