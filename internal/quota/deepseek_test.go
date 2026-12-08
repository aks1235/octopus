package quota

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/bestruirui/octopus/internal/balance"
)

// 余额必须原样转成 Balances, 金额一位都不能改: 前端直接显示这串字符, 转数字就会掉精度。
func TestDeepSeekProvider_MapsBalances(t *testing.T) {
	original := fetchDeepSeekBalance
	t.Cleanup(func() { fetchDeepSeekBalance = original })
	fetchDeepSeekBalance = func(context.Context, *http.Client, string) (*balance.Result, error) {
		return &balance.Result{
			Available: true,
			Entries: []balance.Entry{
				{Currency: "CNY", Total: "110.00", Granted: "10.00", ToppedUp: "100.00"},
				{Currency: "USD", Total: "0.50", Granted: "0.00", ToppedUp: "0.50"},
			},
		}, nil
	}

	snapshot, err := DeepSeekProvider{}.Fetch(context.Background(), nil, Credential{APIKey: "sk-test"})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if !snapshot.AccountAvailable {
		t.Fatal("AccountAvailable = false, want true")
	}
	if len(snapshot.Windows) != 0 {
		t.Fatalf("Windows = %d, want 0: 余额账户不该给窗口", len(snapshot.Windows))
	}
	if len(snapshot.Balances) != 2 {
		t.Fatalf("len(Balances) = %d, want 2", len(snapshot.Balances))
	}
	first := snapshot.Balances[0]
	if first.Currency != "CNY" || first.Total != "110.00" || first.Granted != "10.00" || first.ToppedUp != "100.00" {
		t.Fatalf("Balances[0] = %+v, want CNY 110.00 / 10.00 / 100.00", first)
	}
}

// 上游错误要原样抛给调用方: 编排层据此落 error 并保留上一次的余额。
func TestDeepSeekProvider_PropagatesError(t *testing.T) {
	original := fetchDeepSeekBalance
	t.Cleanup(func() { fetchDeepSeekBalance = original })
	fetchDeepSeekBalance = func(context.Context, *http.Client, string) (*balance.Result, error) {
		return nil, errors.New("deepseek balance: HTTP 401: invalid key")
	}

	if _, err := (DeepSeekProvider{}).Fetch(context.Background(), nil, Credential{APIKey: "sk-bad"}); err == nil {
		t.Fatal("Fetch() error = nil, want 401")
	}
}
