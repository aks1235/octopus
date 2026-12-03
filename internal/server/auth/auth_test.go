package auth

import (
	"errors"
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

// signForTest 按当前用户口令签一个 token。测试进程里用户未初始化, 密钥即空串;
// 需要"密钥不对"的用例自己传另一把。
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
// "凭据自然到期"和"用户名密码变过导致全部凭据作废"。
func TestParseTokenClaimsErrClassifies(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		token := signForTest(t, newClaims(time.Minute, time.Hour), []byte(""))
		if _, err := ParseTokenClaimsErr(token); err != nil {
			t.Fatalf("ParseTokenClaimsErr() error = %v, want nil", err)
		}
	})

	t.Run("expired", func(t *testing.T) {
		token := signForTest(t, newClaims(2*time.Hour, -time.Hour), []byte(""))
		if _, err := ParseTokenClaimsErr(token); !errors.Is(err, jwt.ErrTokenExpired) {
			t.Fatalf("ParseTokenClaimsErr() error = %v, want ErrTokenExpired", err)
		}
	})

	t.Run("wrong secret", func(t *testing.T) {
		// 改过密码或恢复过备份后, 旧 token 的签名与当前口令对不上, 属于另一类失效。
		token := signForTest(t, newClaims(time.Minute, time.Hour), []byte("previous-password"))
		if _, err := ParseTokenClaimsErr(token); err == nil {
			t.Fatal("ParseTokenClaimsErr() error = nil, want signature mismatch")
		}
	})

	t.Run("garbage", func(t *testing.T) {
		if _, err := ParseTokenClaimsErr("not-a-jwt"); err == nil {
			t.Fatal("ParseTokenClaimsErr() error = nil, want malformed token error")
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
