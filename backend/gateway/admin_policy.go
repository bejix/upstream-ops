// 组级重试、故障转移与首字超时策略的 clamp / 生效判定。
package gateway

import (
	"errors"
	"strings"
	"time"
)

func (svc *Service) clampGroupRetryPolicy(retryCount, failoverMax, cooldownSec int) (int, int, int) {
	if retryCount < 0 {
		retryCount = 0
	}
	if retryCount > 10 {
		retryCount = 10
	}
	if failoverMax < 0 {
		failoverMax = 0
	}
	if failoverMax > 32 {
		failoverMax = 32
	}
	if cooldownSec < 0 {
		cooldownSec = 0
	}
	if cooldownSec > 86400 {
		cooldownSec = 86400
	}
	return retryCount, failoverMax, cooldownSec
}

// clampFirstTokenTimeoutSec 0=关闭；1～300 秒有效（小于 1 且非 0 时抬到 1）。
func (svc *Service) clampFirstTokenTimeoutSec(sec int) int {
	if sec <= 0 {
		return 0
	}
	if sec < 1 {
		return 1
	}
	if sec > 300 {
		return 300
	}
	return sec
}

// effectiveFirstTokenTimeout 决定本 attempt 实际使用的首字超时。
// 首字超时按渠道/路由独立计时，仅用于「失败后还能顺延到其它路由」时的快失败；
// 已是本请求最后一条可试路由时关闭（返回 0），让最后一枪老实等上游，避免无意义掐断。
func (svc *Service) effectiveFirstTokenTimeout(
	configured time.Duration,
	retryEnabled, failoverEnabled bool,
	failoversDone, failoverMax int,
	hasMoreRoutesAfterCurrent bool,
) time.Duration {
	if configured <= 0 {
		return 0
	}
	canFailoverToOther := retryEnabled && failoverEnabled &&
		failoversDone < failoverMax && hasMoreRoutesAfterCurrent
	if !canFailoverToOther {
		return 0
	}
	return configured
}

// errFirstTokenTimeout 首字超时，按传输类错误走重试/顺延。
var errFirstTokenTimeout = errors.New("first token timeout")

// errEmptyUpstreamStream 上游 2xx 但没有任何 SSE 事件（空流，或 200 携带非 SSE 错误体）。
var errEmptyUpstreamStream = errors.New("upstream returned empty stream")

func (svc *Service) isFirstTokenTimeout(err error) bool {
	return err != nil && (errors.Is(err, errFirstTokenTimeout) || strings.Contains(err.Error(), "first token timeout"))
}
