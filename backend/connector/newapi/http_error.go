package newapi

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bejix/upstream-ops/backend/connector"
)

// newAPIErrorBody 新版 NewAPI（rc.41+）web 接口错误体：
// {success:false, message, message_key, message_params, code}，code 为稳定错误码。
type newAPIErrorBody struct {
	Code          string         `json:"code"`
	MessageParams map[string]any `json:"message_params"`
}

// newAPIHTTPError 在通用 HTTP 错误之上识别新版访问令牌的稳定错误码，给出可操作的中文提示；
// 无法识别时与 connector.HTTPStatusError 一致。
func newAPIHTTPError(statusCode int, body []byte) error {
	base := connector.HTTPStatusError(statusCode, body)
	var payload newAPIErrorBody
	if err := json.Unmarshal(body, &payload); err != nil {
		return base
	}
	switch strings.TrimSpace(payload.Code) {
	case "ACCESS_TOKEN_LEGACY_RETIRED":
		return fmt.Errorf("旧版 32 位系统访问令牌已被上游 NewAPI 停用，请在 NewAPI「安全设置 / 访问令牌」创建 nap_ 开头的新令牌并更新渠道凭据（%w）", base)
	case "ACCESS_TOKEN_SCOPE_DENIED":
		scope := strings.TrimSpace(fmt.Sprint(payload.MessageParams["scope"]))
		if scope == "" || scope == "<nil>" {
			scope = "未知"
		}
		return fmt.Errorf("NewAPI 访问令牌缺少作用域 %s，请在 NewAPI 编辑该令牌勾选后重试（%w）", scope, base)
	case "ACCESS_TOKEN_EXPIRED":
		return fmt.Errorf("NewAPI 访问令牌已过期，请在 NewAPI 重新创建令牌并更新渠道凭据（%w）", base)
	case "ACCESS_TOKEN_ROUTE_UNDECLARED", "AUTH_SESSION_REQUIRED":
		return fmt.Errorf("该 NewAPI 接口不接受访问令牌，需要改用账号密码登录或 Cookie 模式（%w）", base)
	}
	return base
}
