// Gemini 流式输出形态：客户端未带 alt=sse 时，Gemini 返回的是一个逐步写出的 JSON 数组。
package gateway

import (
	"bytes"
	"strings"

	"github.com/gin-gonic/gin"
)

// geminiJSONArrayWriter 把写给 Gemini 客户端的 SSE 帧改写为 JSON 数组流：
// 第一个 data 前写 "["，之后用 "," 分隔，结束时补 "]"；注释帧（keepalive）改写为换行（JSON 允许的空白）。
// 只在响应 Content-Type 为 text/event-stream 时改写；提交前的错误等普通 JSON 响应原样透传。
type geminiJSONArrayWriter struct {
	gin.ResponseWriter
	decided bool
	rewrite bool
	started bool
	pending []byte
}

func newGeminiJSONArrayWriter(w gin.ResponseWriter) *geminiJSONArrayWriter {
	return &geminiJSONArrayWriter{ResponseWriter: w}
}

// decide 首次写出前按 Content-Type 决定是否改写（此时响应头尚未发出，可以改成 application/json）。
func (w *geminiJSONArrayWriter) decide() {
	if w.decided {
		return
	}
	w.decided = true
	if strings.HasPrefix(strings.ToLower(w.Header().Get("Content-Type")), "text/event-stream") {
		w.rewrite = true
		w.Header().Set("Content-Type", "application/json")
	}
}

func (w *geminiJSONArrayWriter) WriteHeaderNow() {
	w.decide()
	w.ResponseWriter.WriteHeaderNow()
}

func (w *geminiJSONArrayWriter) Flush() {
	w.decide()
	w.ResponseWriter.Flush()
}

func (w *geminiJSONArrayWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func (w *geminiJSONArrayWriter) Write(b []byte) (int, error) {
	w.decide()
	if !w.rewrite {
		return w.ResponseWriter.Write(b)
	}
	w.pending = append(w.pending, b...)
	var out []byte
	for {
		idx := bytes.Index(w.pending, []byte("\n\n"))
		if idx < 0 {
			break
		}
		out = w.appendEvent(out, w.pending[:idx])
		w.pending = w.pending[idx+2:]
	}
	if len(out) > 0 {
		if _, err := w.ResponseWriter.Write(out); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

// appendEvent 把一个 SSE 事件的 data 作为数组元素追加到 out。
func (w *geminiJSONArrayWriter) appendEvent(out, event []byte) []byte {
	var data [][]byte
	for _, line := range bytes.Split(event, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if bytes.HasPrefix(line, []byte("data:")) {
			data = append(data, bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:"))))
		}
	}
	payload := bytes.Join(data, []byte("\n"))
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		// keepalive 注释：写空白保持连接活跃
		return append(out, '\n')
	}
	if w.started {
		out = append(out, ",\r\n"...)
	} else {
		out = append(out, '[')
		w.started = true
	}
	return append(out, payload...)
}

// finish 请求结束时收尾：补齐残留事件与 "]"。只在改写模式下生效。
func (w *geminiJSONArrayWriter) finish() {
	if !w.rewrite {
		return
	}
	var out []byte
	if len(bytes.TrimSpace(w.pending)) > 0 {
		out = w.appendEvent(out, w.pending)
	}
	w.pending = nil
	if !w.started {
		out = append(out, '[')
		w.started = true
	}
	out = append(out, ']')
	_, _ = w.ResponseWriter.Write(out)
	w.ResponseWriter.Flush()
}
