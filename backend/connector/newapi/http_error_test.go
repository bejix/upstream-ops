package newapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bejix/upstream-ops/backend/connector"
)

func TestNewAPIHTTPErrorRecognizesAccessTokenCodes(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"legacy retired", 401, `{"success":false,"message":"Legacy access tokens have been retired. Create a new access token in security settings","code":"ACCESS_TOKEN_LEGACY_RETIRED"}`, "nap_"},
		{"scope denied", 403, `{"success":false,"message":"The access token lacks the required permission: usage:read","message_params":{"scope":"usage:read"},"code":"ACCESS_TOKEN_SCOPE_DENIED"}`, "缺少作用域 usage:read"},
		{"expired", 401, `{"success":false,"message":"expired","code":"ACCESS_TOKEN_EXPIRED"}`, "已过期"},
		{"session required", 403, `{"success":false,"message":"x","code":"AUTH_SESSION_REQUIRED"}`, "不接受访问令牌"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := newAPIHTTPError(tc.status, []byte(tc.body))
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want contains %q", err, tc.want)
			}
		})
	}
}

func TestNewAPIHTTPErrorFallsBackToGenericError(t *testing.T) {
	body := []byte(`{"success":false,"message":"boom"}`)
	if got, want := newAPIHTTPError(500, body).Error(), connector.HTTPStatusError(500, body).Error(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := newAPIHTTPError(502, []byte("<html><title>Bad Gateway</title></html>")).Error(); got != "status 502: Bad Gateway" {
		t.Fatalf("got %q", got)
	}
}

func TestCheckAuthReportsLegacyTokenRetired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"success":false,"message":"retired","code":"ACCESS_TOKEN_LEGACY_RETIRED"}`))
	}))
	defer srv.Close()

	err := New().CheckAuth(context.Background(), &connector.Channel{SiteURL: srv.URL}, &connector.AuthSession{AccessToken: "0123456789abcdef0123456789abcdef", UserID: "1"})
	if err == nil || !strings.Contains(err.Error(), "旧版 32 位系统访问令牌已被上游 NewAPI 停用") {
		t.Fatalf("err = %v", err)
	}
}
