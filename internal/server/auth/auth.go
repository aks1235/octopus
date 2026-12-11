package auth

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/conf"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/golang-jwt/jwt/v5"
)

// CookieName 是面板登录凭据的 cookie 名。
//
// 带产品前缀而不是裸 "auth": cookie 按 host 隔离但不区分端口, 同一台机器上同时跑两个
// Octopus(或别的同样用 "auth" 的服务)时会同名互相覆盖, 用户看到的是"用着用着被踢回登录页"。
const CookieName = "octopus_auth"

// ErrSecretUnavailable 表示签名密钥取不到(数据库未就绪、设置项缺失等)。
//
// 这是服务端故障, 不是凭据问题: 调用方必须回 5xx 并且**不要**删除用户的 cookie。
// 若按 401 处理, 前端会登出并清掉一张本来有效的凭据 —— 一次数据库抖动就变成一次掉线。
var ErrSecretUnavailable = errors.New("auth signing secret unavailable")

var (
	signingKeyMu sync.Mutex
	signingKey   []byte
)

// signingSecret 返回面板 token 的签名密钥, 首次调用时生成并持久化。
//
// 早先的密钥由「用户名 + 密码哈希」派生, 好处是改密码天然吊销全部设备, 代价是恢复一次备份、
// 或改一次密码, 所有已登录设备就同时掉线。改成独立随机密钥后, 登录态只与密钥有关, 与账号口令解耦。
//
// 失败不缓存: 密钥读取依赖数据库就绪, 启动早期的一次失败不该让进程此后永久无法登录。
func signingSecret() ([]byte, error) {
	signingKeyMu.Lock()
	defer signingKeyMu.Unlock()
	if signingKey != nil {
		return signingKey, nil
	}

	value, err := ensureSigningSecret(
		func() (string, error) { return op.SettingGetString(model.SettingKeyAuthSecret) },
		func(v string) error { return op.SettingSetString(model.SettingKeyAuthSecret, v) },
	)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSecretUnavailable, err)
	}
	signingKey = []byte(value)
	return signingKey, nil
}

// ensureSigningSecret 取已有密钥, 为空则生成一把并写回。
//
// 读写由调用方注入: 生产走设置表, 单测用内存实现, 这样"重启后密钥不变"这条关键语义
// 不必靠真的起一个数据库来验证。
func ensureSigningSecret(read func() (string, error), write func(string) error) (string, error) {
	value, err := read()
	if err != nil {
		return "", fmt.Errorf("read auth secret: %w", err)
	}
	if strings.TrimSpace(value) != "" {
		return value, nil
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate auth secret: %w", err)
	}
	value = hex.EncodeToString(buf)
	if err := write(value); err != nil {
		return "", fmt.Errorf("persist auth secret: %w", err)
	}
	return value, nil
}

func GenerateJWTToken(expiresSec int) (string, int, error) {
	secret, err := signingSecret()
	if err != nil {
		return "", 0, err
	}
	return generateJWTToken(expiresSec, secret)
}

// generateJWTToken 用给定密钥签发, 与持久化层解耦, 便于单测覆盖各类有效期。
func generateJWTToken(expiresSec int, secret []byte) (string, int, error) {
	now := time.Now()
	maxAge := int((15 * time.Minute).Seconds())
	if expiresSec > 0 {
		maxAge = expiresSec
	} else if expiresSec == -1 {
		maxAge = int((30 * 24 * time.Hour).Seconds())
	}
	claims := &jwt.RegisteredClaims{
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now),
		Issuer:    conf.APP_NAME,
		ExpiresAt: jwt.NewNumericDate(now.Add(time.Duration(maxAge) * time.Second)),
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)
	if err != nil {
		return "", 0, err
	}
	return token, maxAge, nil
}

func VerifyJWTToken(token string) bool {
	_, ok := ParseTokenClaims(token)
	return ok
}

// ParseTokenClaims 校验 token 并返回声明，口径与 VerifyJWTToken 一致。
// 额外暴露 iat/exp，供中间件判断是否需要滑动续期。
func ParseTokenClaims(token string) (*jwt.RegisteredClaims, bool) {
	claims, err := ParseTokenClaimsErr(token)
	if err != nil {
		return nil, false
	}
	return claims, true
}

// ParseTokenClaimsErr 与 ParseTokenClaims 同口径，但把失败原因交回调用方。
//
// 存在的理由是排查"隔一夜就被踢回登录页"这类问题：cookie 没带过来、过期、
// 还是签名与当前密钥对不上（密钥被改、恢复过备份），三种原因的处理完全不同，
// 只回一个 bool 就只能靠猜。中间件只在失败时调用，不进入正常路径。
func ParseTokenClaimsErr(token string) (*jwt.RegisteredClaims, error) {
	secret, err := signingSecret()
	if err != nil {
		return nil, err
	}
	return parseTokenClaimsErr(token, secret)
}

// parseTokenClaimsErr 用给定密钥校验, 与持久化层解耦。
func parseTokenClaimsErr(token string, secret []byte) (*jwt.RegisteredClaims, error) {
	claims := &jwt.RegisteredClaims{}
	jwtToken, err := jwt.ParseWithClaims(token, claims,
		func(token *jwt.Token) (interface{}, error) {
			return secret, nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
	)
	if err != nil {
		return nil, err
	}
	if !jwtToken.Valid {
		return nil, jwt.ErrTokenInvalidClaims
	}
	return claims, nil
}

// RenewalExpire 判断是否需要滑动续期：当剩余有效期不足签发时长的一半时，
// 返回原始签发时长（秒），由调用方用同一时长重发 cookie。
//
// 这样「信任此设备」的 30 天凭据只要还在使用就不会被固定到期日硬踢下线，
// 停止使用后仍然会在最后一刻失效。
func RenewalExpire(claims *jwt.RegisteredClaims) (int, bool) {
	if claims == nil || claims.IssuedAt == nil || claims.ExpiresAt == nil {
		return 0, false
	}
	total := claims.ExpiresAt.Sub(claims.IssuedAt.Time)
	if total <= 0 {
		return 0, false
	}
	if time.Until(claims.ExpiresAt.Time) > total/2 {
		return 0, false
	}
	return int(total.Seconds()), true
}

func GenerateAPIKey() string {
	const keyChars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	b := make([]byte, 48)
	maxI := big.NewInt(int64(len(keyChars)))
	for i := range b {
		n, err := rand.Int(rand.Reader, maxI)
		if err != nil {
			return ""
		}
		b[i] = keyChars[n.Int64()]
	}
	return "sk-" + conf.APP_NAME + "-" + string(b)
}
