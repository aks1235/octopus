package middleware

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/auth"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/charmbracelet/log"
	"github.com/gin-gonic/gin"
)

func Auth() gin.HandlerFunc {
	return func(c *gin.Context) {
		token, err := c.Cookie(auth.CookieName)
		if err != nil || token == "" {
			// 以前这里完全静默, 线上排查「每天早上都要重新输密码」时无法区分
			// 「凭据被服务端拒绝」和「请求压根没带 cookie」, 只能靠猜。留一条即可, 不打印凭据。
			log.Warnf("auth cookie missing: %s %s", c.Request.Method, c.Request.URL.Path)
			resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
			c.Abort()
			return
		}
		claims, err := auth.ParseTokenClaimsErr(token)
		if err != nil {
			// 密钥取不到是服务端自己的故障: 回 5xx 且**保留** cookie。
			// 按 401 处理会连带触发前端登出并删掉一张本来有效的凭据。
			if errors.Is(err, auth.ErrSecretUnavailable) {
				log.Errorf("auth: signing secret unavailable: %v", err)
				resp.Error(c, http.StatusInternalServerError, resp.ErrInternalServer)
				c.Abort()
				return
			}
			// 不打印 token 本身: 它是可直接复用的凭据, 而错误原因已经足够定位问题 ——
			// expired 表示凭据自然到期, signature 类错误说明签名密钥变了(改过密钥/恢复过备份),
			// 两种情况的处置完全不同, 线上只回一个 401 就只能靠猜。
			log.Warnf("auth cookie rejected: %v", err)
			c.SetCookie(auth.CookieName, "", -1, "/", "", false, false)
			resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
			c.Abort()
			return
		}
		// 滑动续期：剩余有效期不足一半时，用原时长重发 cookie。
		// 失败只告警，不影响本次请求。
		if expire, needRenew := auth.RenewalExpire(claims); needRenew {
			if newToken, maxAge, err := auth.GenerateJWTToken(expire); err != nil {
				log.Warnf("renew auth cookie failed: %v", err)
			} else {
				c.SetCookie(auth.CookieName, newToken, maxAge, "/", "", false, false)
			}
		}
		c.Next()
	}
}

func APIKeyAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		var apiKey string

		if key := c.Request.Header.Get("x-api-key"); key != "" {
			apiKey = key
		} else if authorization := c.Request.Header.Get("Authorization"); authorization != "" {
			apiKey = strings.TrimPrefix(authorization, "Bearer ")
		}

		if apiKey == "" {
			resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
			c.Abort()
			return
		}

		apiKeyObj, err := op.APIKeyGetByAPIKey(apiKey, c.Request.Context())
		if err != nil {
			resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
			c.Abort()
			return
		}
		if !apiKeyObj.Enabled {
			resp.Error(c, http.StatusUnauthorized, "API key is disabled")
			c.Abort()
			return
		}
		if apiKeyObj.ExpireAt > 0 && apiKeyObj.ExpireAt < time.Now().Unix() {
			resp.Error(c, http.StatusUnauthorized, "API key has expired")
			c.Abort()
			return
		}
		statsAPIKey := op.StatsAPIKeyGet(apiKeyObj.ID)
		if apiKeyObj.MaxCost > 0 && apiKeyObj.MaxCost < statsAPIKey.StatsMetrics.OutputCost+statsAPIKey.StatsMetrics.InputCost {
			resp.Error(c, http.StatusUnauthorized, "API key has reached the max cost")
			c.Abort()
			return
		}
		c.Set("supported_models", apiKeyObj.SupportedModels)
		c.Set("api_key_id", apiKeyObj.ID)
		c.Next()
	}
}
