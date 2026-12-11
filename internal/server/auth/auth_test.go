package auth

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func newClaims(issuedAgo, remaining time.Duration) *jwt.RegisteredClaims {
	now := time.Now()
	return &jwt.RegisteredClaims{
		IssuedAt:  jwt.NewNumericDate(now.Add(-issuedAgo)),
		ExpiresAt: jwt.NewNumericDate(now.Add(remaining)),
	}
}

// signForTest 用给定密钥签一个 token, 便于构造"签名对不上"的用例。
func signForTest(t *testing.T, claims *jwt.RegisteredClaims, secret []byte) string {
	t.Helper()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return signed
}

// TestParseTokenClaimsErrClassifies 验证 401 的三种来源能被区分开:
// 过期、签名对不上、以及正常凭据。中间件靠这个分类打日志, 只回 bool 就分不清
// "凭据自然到期"和"签名密钥变过导致全部凭据作废"。
func TestParseTokenClaimsErrClassifies(t *testing.T) {
	secret := []byte("test-signing-key")

	t.Run("valid", func(t *testing.T) {
		token := signForTest(t, newClaims(time.Minute, time.Hour), secret)
		if _, err := parseTokenClaimsErr(token, secret); err != nil {
			t.Fatalf("parseTokenClaimsErr() error = %v, want nil", err)
		}
	})

	t.Run("expired", func(t *testing.T) {
		token := signForTest(t, newClaims(2*time.Hour, -time.Hour), secret)
		if _, err := parseTokenClaimsErr(token, secret); !errors.Is(err, jwt.ErrTokenExpired) {
			t.Fatalf("parseTokenClaimsErr() error = %v, want ErrTokenExpired", err)
		}
	})

	t.Run("wrong secret", func(t *testing.T) {
		// 密钥被改过或恢复过备份后, 旧 token 的签名与新密钥对不上, 属于另一类失效。
		token := signForTest(t, newClaims(time.Minute, time.Hour), []byte("previous-secret"))
		if _, err := parseTokenClaimsErr(token, secret); err == nil {
			t.Fatal("parseTokenClaimsErr() error = nil, want signature mismatch")
		}
	})

	t.Run("garbage", func(t *testing.T) {
		if _, err := parseTokenClaimsErr("not-a-jwt", secret); err == nil {
			t.Fatal("parseTokenClaimsErr() error = nil, want malformed token error")
		}
	})
}

// TestEnsureSigningSecret 覆盖签名密钥的三种情形:
// 已有密钥必须原样复用(重启后登录态才不会全掉)、空值必须生成并写回、读写失败必须上抛。
func TestEnsureSigningSecret(t *testing.T) {
	t.Run("reuse existing", func(t *testing.T) {
		written := false
		value, err := ensureSigningSecret(
			func() (string, error) { return "existing-secret", nil },
			func(string) error { written = true; return nil },
		)
		if err != nil {
			t.Fatalf("ensureSigningSecret() error = %v", err)
		}
		if value != "existing-secret" {
			t.Errorf("value = %q, want existing-secret", value)
		}
		if written {
			t.Error("existing secret must not be rewritten; a new value would log every device out")
		}
	})

	t.Run("generate when empty", func(t *testing.T) {
		var persisted string
		value, err := ensureSigningSecret(
			func() (string, error) { return "  ", nil },
			func(v string) error { persisted = v; return nil },
		)
		if err != nil {
			t.Fatalf("ensureSigningSecret() error = %v", err)
		}
		if len(value) != 64 {
			t.Errorf("generated secret length = %d, want 64 hex chars", len(value))
		}
		if persisted != value {
			t.Errorf("persisted = %q, want %q", persisted, value)
		}
	})

	t.Run("read error", func(t *testing.T) {
		if _, err := ensureSigningSecret(
			func() (string, error) { return "", errors.New("db down") },
			func(string) error { return nil },
		); err == nil {
			t.Fatal("ensureSigningSecret() error = nil, want read error")
		}
	})

	t.Run("write error", func(t *testing.T) {
		if _, err := ensureSigningSecret(
			func() (string, error) { return "", nil },
			func(string) error { return errors.New("db down") },
		); err == nil {
			t.Fatal("ensureSigningSecret() error = nil, want write error")
		}
	})
}

func TestRenewalExpire(t *testing.T) {
	const day = 24 * time.Hour

	cases := []struct {
		name   string
		claims *jwt.RegisteredClaims
		wantOK bool
		want   int
	}{
		{
			name:   "刚签发的 30 天凭据不续期",
			claims: newClaims(0, 30*day),
			wantOK: false,
		},
		{
			name:   "30 天凭据用掉 20 天后续期",
			claims: newClaims(20*day, 10*day),
			wantOK: true,
			want:   int((30 * day).Seconds()),
		},
		{
			name:   "1 天凭据只剩 4 小时后续期",
			claims: newClaims(20*time.Hour, 4*time.Hour),
			wantOK: true,
			want:   int(day.Seconds()),
		},
		{
			name:   "1 天凭据刚开始用不续期",
			claims: newClaims(time.Hour, 23*time.Hour),
			wantOK: false,
		},
		{
			name:   "缺少签发时间不续期",
			claims: &jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute))},
			wantOK: false,
		},
		{
			name:   "声明为空不续期",
			claims: nil,
			wantOK: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := RenewalExpire(c.claims)
			if ok != c.wantOK {
				t.Fatalf("RenewalExpire() ok = %v, want %v", ok, c.wantOK)
			}
			if ok && got != c.want {
				t.Fatalf("RenewalExpire() expire = %d, want %d", got, c.want)
			}
		})
	}
}

// TestSecretUnavailableIsClassifiable 保证「密钥取不到」能被包成可识别错误。
//
// 中间件用 errors.Is 区分「服务端故障(回 5xx, 保留 cookie)」和「凭据失效(回 401, 清 cookie)」,
// 这里一旦退化成普通错误, 一次数据库抖动就会重新变成一次掉线。
func TestSecretUnavailableIsClassifiable(t *testing.T) {
	err := fmt.Errorf("%w: %v", ErrSecretUnavailable, errors.New("read auth secret: database is locked"))
	if !errors.Is(err, ErrSecretUnavailable) {
		t.Fatalf("errors.Is(err, ErrSecretUnavailable) = false, want true")
	}
	if errors.Is(errors.New("token is expired"), ErrSecretUnavailable) {
		t.Fatal("凭据失效不应被识别为密钥不可用")
	}
}
