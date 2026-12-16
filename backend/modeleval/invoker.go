package modeleval

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bejix/upstream-ops/backend/gateway"
	"github.com/bejix/upstream-ops/backend/storage"
)

// UsageLookup 按网关 request id 查用量日志（由 storage.GatewayUsageLogs 实现）。
type UsageLookup interface {
	ListByRequestID(requestID string) ([]storage.GatewayUsageLog, error)
}

// Invoker 在进程内调用网关：对 gin engine 直接 ServeHTTP，走真实路由、网关密钥与故障转移，
// 不经过 TCP。鉴权用 gateway.WithInternalGatewayKey，不需要密钥明文。
type Invoker struct {
	Handler   http.Handler
	Usage     UsageLookup
	UserAgent string
	// UsageWait 等待用量日志落库的最长时间（网关在 handler 返回前同步写入，这里只做兜底轮询）。
	UsageWait time.Duration
	// MaxBody 响应体最多缓存的字节数，超出部分丢弃并标记截断。
	MaxBody int
}

// InvokeRequest 一次调用。
type InvokeRequest struct {
	GatewayKeyID uint
	Protocol     string
	Model        string
	Prompt       PromptSpec
	Effort       string
}

// InvokeResult 调用结果。
type InvokeResult struct {
	RequestID      string
	HTTPStatus     int
	Body           []byte
	BodyTruncated  bool
	Output         parsedOutput
	ExpectedEffort string
	// 客户端侧（进程内）测量
	ClientDurationMS   int64
	ClientFirstTokenMS *int64
	// Attempts 同一 request id 的全部尝试；FinalUsage 为 attempt 最大的那条
	Attempts   []storage.GatewayUsageLog
	FinalUsage *storage.GatewayUsageLog
	// Err 构造请求失败、超时或取消
	Err error
}

// Invoke 执行一次调用。ctx 的取消与超时会传给网关（上游请求随之中止）。
func (iv *Invoker) Invoke(ctx context.Context, req InvokeRequest) *InvokeResult {
	res := &InvokeResult{}
	built, err := buildRequest(req.Protocol, req.Model, req.Prompt, req.Effort)
	if err != nil {
		res.Err = err
		return res
	}
	res.ExpectedEffort = built.ExpectedEffort

	httpReq, err := http.NewRequestWithContext(
		gateway.WithInternalGatewayKey(ctx, req.GatewayKeyID),
		http.MethodPost, built.Path, bytes.NewReader(built.Body),
	)
	if err != nil {
		res.Err = err
		return res
	}
	httpReq.RemoteAddr = "127.0.0.1:0"
	httpReq.Header.Set("Content-Type", "application/json")
	if req.Prompt.Stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	} else {
		httpReq.Header.Set("Accept", "application/json")
	}
	ua := iv.UserAgent
	if ua == "" {
		ua = UserAgent
	}
	httpReq.Header.Set("User-Agent", ua)
	if built.Kind == "anthropic" {
		httpReq.Header.Set("anthropic-version", "2023-06-01")
	}

	w := newCaptureWriter(ctx, iv.MaxBody)
	w.start = time.Now()
	iv.Handler.ServeHTTP(w, httpReq)
	finished := time.Now()

	res.HTTPStatus = w.statusCode()
	res.Body, res.BodyTruncated = w.bytes()
	res.ClientDurationMS = finished.Sub(w.start).Milliseconds()
	res.RequestID = strings.TrimSpace(w.Header().Get(gateway.HeaderUpstreamOpsRequestID))
	res.Output = parseResponse(built.Kind, res.Body)
	if at, ok := w.timeAtOffset(res.Output.FirstContentOffset); ok {
		ms := at.Sub(w.start).Milliseconds()
		res.ClientFirstTokenMS = &ms
	}
	if err := ctx.Err(); err != nil {
		res.Err = err
	}
	if res.RequestID != "" && iv.Usage != nil {
		res.Attempts = iv.waitUsage(ctx, res.RequestID)
		for i := range res.Attempts {
			if res.FinalUsage == nil || res.Attempts[i].Attempt >= res.FinalUsage.Attempt {
				res.FinalUsage = &res.Attempts[i]
			}
		}
	}
	return res
}

// waitUsage 轮询用量日志，直到出现记录或超时。ctx 已取消时仍短暂查询一次（网关可能已记账）。
func (iv *Invoker) waitUsage(ctx context.Context, requestID string) []storage.GatewayUsageLog {
	wait := iv.UsageWait
	if wait <= 0 {
		wait = 3 * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		rows, err := iv.Usage.ListByRequestID(requestID)
		if err == nil && len(rows) > 0 {
			return rows
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return rows
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// chunkMark 每次 Write 结束时的累计字节数与时间，用于换算首字时间。
type chunkMark struct {
	end int
	at  time.Time
}

// captureWriter 进程内 ResponseWriter：缓存响应体、支持 Flush（网关流式写出时逐块记录时间）。
type captureWriter struct {
	mu        sync.Mutex
	header    http.Header
	status    int
	buf       bytes.Buffer
	written   int
	max       int
	truncated bool
	chunks    []chunkMark
	start     time.Time
	done      <-chan struct{}
}

const defaultMaxCaptureBody = 8 << 20

func newCaptureWriter(ctx context.Context, max int) *captureWriter {
	if max <= 0 {
		max = defaultMaxCaptureBody
	}
	return &captureWriter{header: http.Header{}, max: max, done: ctx.Done()}
}

func (w *captureWriter) Header() http.Header { return w.header }

func (w *captureWriter) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status == 0 {
		w.status = code
	}
}

func (w *captureWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.written += len(p)
	if room := w.max - w.buf.Len(); room > 0 {
		if len(p) > room {
			w.buf.Write(p[:room])
			w.truncated = true
		} else {
			w.buf.Write(p)
		}
	} else if len(p) > 0 {
		w.truncated = true
	}
	w.chunks = append(w.chunks, chunkMark{end: w.written, at: time.Now()})
	return len(p), nil
}

// Flush 实现 http.Flusher；数据已在 Write 时进入缓冲，这里无需额外操作。
func (w *captureWriter) Flush() {}

// CloseNotify 兼容旧接口：请求 context 结束时通知（网关目前未使用）。
func (w *captureWriter) CloseNotify() <-chan bool {
	ch := make(chan bool, 1)
	if w.done != nil {
		go func() {
			<-w.done
			ch <- true
		}()
	}
	return ch
}

func (w *captureWriter) statusCode() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func (w *captureWriter) bytes() ([]byte, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.buf.Bytes()...), w.truncated
}

// timeAtOffset 返回响应体第 offset 字节被写出的时间。
func (w *captureWriter) timeAtOffset(offset int) (time.Time, bool) {
	if offset < 0 {
		return time.Time{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.chunks {
		if c.end >= offset {
			return c.at, true
		}
	}
	return time.Time{}, false
}

// errInvokeCanceled 运行被取消。
var errInvokeCanceled = errors.New("运行已取消")
