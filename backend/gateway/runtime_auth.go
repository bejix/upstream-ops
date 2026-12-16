// 数据面：网关密钥鉴权。
package gateway

import (
	"context"
	"errors"
	"strings"

	"github.com/bejix/upstream-ops/backend/storage"
	"github.com/gin-gonic/gin"
)

// HeaderUpstreamOpsRequestID 网关 request id 响应头，进程内调用方据此关联用量日志。
const HeaderUpstreamOpsRequestID = headerUpstreamOpsRequestID

// internalAuthKey 进程内鉴权的 context 键。类型未导出，包外只能通过 WithInternalGatewayKey 设置；
// 外部 HTTP 请求的 header / query / body 都无法写入 request context，因此不可伪造。
type internalAuthKey struct{}

// WithInternalGatewayKey 返回携带进程内鉴权的 context：网关按 keyID 直接加载密钥，
// 不需要密钥明文（模型测试等进程内调用 engine.ServeHTTP 时使用）。
// 状态、额度与分组校验照常执行；IP 黑白名单不适用于进程内调用，跳过。
func WithInternalGatewayKey(ctx context.Context, keyID uint) context.Context {
	return context.WithValue(ctx, internalAuthKey{}, keyID)
}

// internalGatewayKeyID 读取进程内鉴权的密钥 ID。
func internalGatewayKeyID(ctx context.Context) (uint, bool) {
	if ctx == nil {
		return 0, false
	}
	id, ok := ctx.Value(internalAuthKey{}).(uint)
	return id, ok && id > 0
}

// Authenticate 鉴权并返回 AuthResult。
func (rt *Runtime) Authenticate(c *gin.Context) (*AuthResult, error) {
	var key *storage.GatewayKey
	if keyID, internal := internalGatewayKeyID(c.Request.Context()); internal {
		k, err := rt.Keys.FindByID(keyID)
		if err != nil {
			return nil, errors.New("invalid api key")
		}
		if k.Status != storage.GatewayKeyStatusActive {
			return nil, errors.New("api key disabled")
		}
		key = k
	} else {
		raw := requestAPIKey(c)
		if raw == "" {
			return nil, errors.New("missing api key")
		}
		k, err := rt.Keys.FindByHash(HashAPIKey(raw))
		if err != nil {
			return nil, errors.New("invalid api key")
		}
		if k.Status != storage.GatewayKeyStatusActive {
			return nil, errors.New("api key disabled")
		}
		if err := rt.checkIPAccess(c.ClientIP(), k.IPWhitelistJSON, k.IPBlacklistJSON); err != nil {
			return nil, err
		}
		key = k
	}
	if key.Quota > 0 && key.QuotaUsed >= key.Quota {
		return nil, errors.New("api key quota exceeded")
	}
	group, err := rt.Groups.FindByID(key.GroupID)
	if err != nil {
		return nil, errors.New("gateway group not found")
	}
	if group.Status != storage.GatewayGroupStatusActive {
		return nil, errors.New("gateway group disabled")
	}
	return &AuthResult{Key: key, Group: group}, nil
}

// requestAPIKey 按顺序读取网关密钥：Authorization: Bearer、x-api-key、x-goog-api-key（Gemini SDK 默认），
// 最后是 Gemini REST 的 ?key=。查询串只在 /v1beta 下接受，避免其它路径把密钥写进 URL。
func requestAPIKey(c *gin.Context) string {
	if raw := strings.TrimSpace(c.GetHeader("Authorization")); len(raw) > 7 && strings.EqualFold(raw[:7], "bearer ") {
		return strings.TrimSpace(raw[7:])
	}
	for _, h := range []string{"x-api-key", "x-goog-api-key"} {
		if raw := strings.TrimSpace(c.GetHeader(h)); raw != "" {
			return raw
		}
	}
	if strings.HasPrefix(c.Request.URL.Path, "/v1beta/") {
		return strings.TrimSpace(c.Query("key"))
	}
	return ""
}
