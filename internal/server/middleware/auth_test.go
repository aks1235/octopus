package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestAuthMissingCookieKeepsClientState 校验「没带 cookie」这一支只回 401, 不下发删除指令。
//
// 这一支如果顺手清 cookie, 就会把「浏览器启动早期请求没带上凭据」这种一次性误判
// 变成永久掉线: 用户第二天打开面板会看到登录页, 而且刷新也回不去。
func TestAuthMissingCookieKeepsClientState(t *testing.T) {
	gin.SetMode(gin.TestMode)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/user/status", nil)

	Auth()(c)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusUnauthorized)
	}
	if got := w.Header().Get("Set-Cookie"); got != "" {
		t.Fatalf("missing cookie must not clear client state, got Set-Cookie = %q", got)
	}
	if !c.IsAborted() {
		t.Fatal("request should be aborted")
	}
}
