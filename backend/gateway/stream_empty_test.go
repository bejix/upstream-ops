package gateway

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bejix/upstream-ops/backend/gateway/protocol"
	"github.com/gin-gonic/gin"
)

func runEmptyStreamCase(t *testing.T, body string, inbound, upstream protocolKind, converted bool) (streamAttemptResult, *flushRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)

	svc := &Service{}
	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	res := svc.forwardStream(
		c.Request.Context(), c, &upstreamTarget{BaseURL: srv.URL, APIKey: "k"}, "/v1/responses", http.MethodPost,
		nil, []byte(`{"model":"m","stream":true}`), inbound, upstream, "m", converted, 0,
	)
	return res, rec
}

func TestForwardStream_EmptyStreamFailsWithoutCommit(t *testing.T) {
	cases := []struct {
		name              string
		inbound, upstream protocolKind
		converted         bool
	}{
		{"passthrough chat", protocol.KindOpenAIChat, protocol.KindOpenAIChat, false},
		{"responses to anthropic", protocol.KindAnthropic, protocol.KindOpenAIResponses, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, rec := runEmptyStreamCase(t, ": PING\n\n", tc.inbound, tc.upstream, tc.converted)
			if res.Committed || rec.Body.Len() > 0 {
				t.Fatalf("empty stream must not commit, body=%q", rec.Body.String())
			}
			if !errors.Is(res.Err, errEmptyUpstreamStream) {
				t.Fatalf("err = %v, want empty stream", res.Err)
			}
		})
	}
}

func TestForwardStream_JSONErrorBodyWith200FailsWithoutCommit(t *testing.T) {
	res, rec := runEmptyStreamCase(t, `{"error":{"message":"quota exhausted","type":"insufficient_quota"}}`, protocol.KindOpenAIChat, protocol.KindOpenAIChat, false)
	if res.Committed || rec.Body.Len() > 0 {
		t.Fatalf("200 JSON error must not commit, body=%q", rec.Body.String())
	}
	if !errors.Is(res.Err, errEmptyUpstreamStream) || !strings.Contains(res.Err.Error(), "quota exhausted") {
		t.Fatalf("err = %v", res.Err)
	}
	if !strings.Contains(string(res.Body), "insufficient_quota") {
		t.Fatalf("body = %q, want upstream text kept", res.Body)
	}
}

func TestSSEBodyHasData(t *testing.T) {
	if sseBodyHasData([]byte(": PING\n\ndata: [DONE]\n\n")) {
		t.Fatal("ping and [DONE] only must count as empty")
	}
	if !sseBodyHasData([]byte("event: x\ndata: {\"a\":1}\n\n")) {
		t.Fatal("data event must count")
	}
}

func TestAppendNonSSETextCaps(t *testing.T) {
	var b bytes.Buffer
	appendNonSSEText(&b, []string{": PING", "data: {}", strings.Repeat("x", maxNonSSEErrorText+100), "more"})
	if b.Len() != maxNonSSEErrorText {
		t.Fatalf("len = %d, want %d", b.Len(), maxNonSSEErrorText)
	}
}
