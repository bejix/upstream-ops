package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRequestAPIKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name    string
		url     string
		headers map[string]string
		want    string
	}{
		{"bearer", "/v1/chat/completions", map[string]string{"Authorization": "Bearer sk-a"}, "sk-a"},
		{"bearer case-insensitive", "/v1/chat/completions", map[string]string{"Authorization": "bearer  sk-a "}, "sk-a"},
		{"x-api-key", "/v1/messages", map[string]string{"x-api-key": "sk-b"}, "sk-b"},
		{"x-goog-api-key", "/v1beta/models/gemini:generateContent", map[string]string{"x-goog-api-key": "sk-c"}, "sk-c"},
		{"gemini query key", "/v1beta/models/gemini:generateContent?key=sk-d", nil, "sk-d"},
		{"header wins over query", "/v1beta/models?key=sk-d", map[string]string{"x-goog-api-key": "sk-c"}, "sk-c"},
		{"query ignored outside v1beta", "/v1/chat/completions?key=sk-d", nil, ""},
		{"non-bearer authorization falls through", "/v1/messages", map[string]string{"Authorization": "Basic abc", "x-api-key": "sk-b"}, "sk-b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, tc.url, nil)
			for k, v := range tc.headers {
				c.Request.Header.Set(k, v)
			}
			if got := requestAPIKey(c); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsSensitiveHeaderGoogAPIKey(t *testing.T) {
	if !(&Service{}).isSensitiveHeader("X-Goog-Api-Key") {
		t.Fatal("x-goog-api-key must be redacted")
	}
}
