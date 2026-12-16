// 直连渠道协议、鉴权样式归一化与密钥提示。
package gateway

import (
	"strings"

	"github.com/bejix/upstream-ops/backend/storage"
)

func (svc *Service) normalizeUpstreamProtocol(v string) string {
	up := strings.ToLower(strings.TrimSpace(v))
	switch up {
	case storage.GatewayUpstreamProtocolOpenAI,
		"chat", "chat_completions":
		// 历史 openai / 别名 → 明确的 chat
		return storage.GatewayUpstreamProtocolOpenAIChat
	case storage.GatewayUpstreamProtocolOpenAIChat,
		storage.GatewayUpstreamProtocolOpenAIResponses,
		storage.GatewayUpstreamProtocolAnthropic,
		storage.GatewayUpstreamProtocolGemini:
		return up
	case "responses":
		return storage.GatewayUpstreamProtocolOpenAIResponses
	default:
		return storage.GatewayUpstreamProtocolAuto
	}
}

func (svc *Service) normalizeProviderProtocol(v string) string {
	return svc.normalizeUpstreamProtocol(v)
}

// routeUpstreamProtocol 路由的上游协议配置：路由显式优先；路由为 auto 且是直连渠道时用渠道默认。
// target 可为 nil（尚未解析上游时只看路由本身）。
func (svc *Service) routeUpstreamProtocol(route *storage.GatewayRoute, target *upstreamTarget) string {
	if route == nil {
		return storage.GatewayUpstreamProtocolAuto
	}
	routeProto := svc.normalizeUpstreamProtocol(route.UpstreamProtocol)
	if route.NormalizeSourceKind() == storage.GatewayRouteSourceProvider &&
		routeProto == storage.GatewayUpstreamProtocolAuto &&
		target != nil && target.Provider != nil {
		if p := svc.normalizeProviderProtocol(target.Provider.UpstreamProtocol); p != storage.GatewayUpstreamProtocolAuto {
			routeProto = p
		}
	}
	return routeProto
}

func (svc *Service) normalizeProviderAuthStyle(v string) string {
	s := strings.ToLower(strings.TrimSpace(v))
	switch s {
	case storage.GatewayProviderAuthBearer, storage.GatewayProviderAuthXAPIKey:
		return s
	default:
		return storage.GatewayProviderAuthBoth
	}
}

func (svc *Service) apiKeyHint(secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return ""
	}
	if len(secret) <= 8 {
		return secret[:1] + "…"
	}
	return secret[:4] + "…" + secret[len(secret)-4:]
}
