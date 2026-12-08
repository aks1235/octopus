package quota

import (
	"context"
	"net/http"

	"github.com/bestruirui/octopus/internal/balance"
)

// fetchDeepSeekBalance 是包级变量而非直接调用 balance.Fetch:
// 单测替换它就能验证归一化逻辑, 不必真的打官方接口。
var fetchDeepSeekBalance = balance.Fetch

// DeepSeekProvider 采集 DeepSeek 官方账户的余额。
//
// DeepSeek 是按量计费, 没有订阅窗口: 接口返回的是账户里还剩多少钱, 可能同时有 CNY 与 USD 两种。
// 因此它只填 Snapshot.Balances, Windows 恒空, 前端在同一张套餐卡片里按金额渲染。
// 凭证直接用渠道里的推理 key —— 官方余额接口 GET /user/balance 就认这把 key, 不需要账号级 AK/SK。
type DeepSeekProvider struct{}

// Fetch 查询余额。域名判定、超时与响应解析复用 balance 包, 只此一份实现。
func (DeepSeekProvider) Fetch(ctx context.Context, client *http.Client, cred Credential) (*Snapshot, error) {
	result, err := fetchDeepSeekBalance(ctx, client, cred.APIKey)
	if err != nil {
		return nil, err
	}
	balances := make([]Balance, 0, len(result.Entries))
	for _, entry := range result.Entries {
		balances = append(balances, Balance{
			Currency: entry.Currency,
			Total:    entry.Total,
			Granted:  entry.Granted,
			ToppedUp: entry.ToppedUp,
		})
	}
	return &Snapshot{Balances: balances, AccountAvailable: result.Available}, nil
}
