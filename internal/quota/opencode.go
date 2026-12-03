package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// opencodeUsageURL 是 OpenCode Go 的套餐用量接口。
//
// 与火山不同, 这里不需要账号级 AK/SK: 额度接口与推理共用同一把 key, 直接 Bearer 即可。
// 官方文档给的是 /inference/go/v1/usage, 与社区实现常用的 /zen/go/v1/usage 等价, 两者实测都通。
// 声明为变量而非 const, 单测换成 httptest 地址时不必打真实上游。
var opencodeUsageURL = "https://opencode.ai/inference/go/v1/usage"

const opencodeTimeout = 10 * time.Second

// OpencodeProvider 采集 OpenCode Go 订阅套餐的额度。
//
// 只返回三个共享窗口(滚动 5 小时/周/月)的已用百分比与重置时刻:
// 接口不提供绝对金额或可用次数, 也不提供逐模型余量, 故 Used/Total 一律为 0。
type OpencodeProvider struct{}

// opencodeUsageResponse 是 /usage 的响应外形。
type opencodeUsageResponse struct {
	Usage struct {
		Rolling opencodeBucket `json:"rolling"`
		Weekly  opencodeBucket `json:"weekly"`
		Monthly opencodeBucket `json:"monthly"`
	} `json:"usage"`
}

// opencodeBucket 是一个窗口。percent 官方声明为 0-100 的整数, 这里按浮点收,
// 免得对方某天改成小数又解不开。
type opencodeBucket struct {
	Status   string   `json:"status"`   // ok 或 rate-limited。
	Percent  *float64 `json:"percent"`  // 已用百分比; 指针用于区分"没给"与"给了 0"。
	ResetsAt string   `json:"resetsAt"` // 重置时刻, ISO 8601。
}

// opencodeErrorResponse 是鉴权/权益类失败的响应外形。
type opencodeErrorResponse struct {
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// Fetch 实现 Provider。
func (OpencodeProvider) Fetch(ctx context.Context, client *http.Client, cred Credential) (*Snapshot, error) {
	if strings.TrimSpace(cred.APIKey) == "" {
		return nil, fmt.Errorf("opencode plan quota: api key is required")
	}
	if client == nil {
		return nil, fmt.Errorf("opencode plan quota: http client is nil")
	}

	ctx, cancel := context.WithTimeout(ctx, opencodeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, opencodeUsageURL, nil)
	if err != nil {
		return nil, fmt.Errorf("opencode plan quota: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+cred.APIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("opencode plan quota: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("opencode plan quota: read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		// 非 200 先把上游的错误说明取出来: 403 的 EntitlementError 直接告诉用户"没有 Go 订阅",
		// 比一个裸状态码有用得多。
		var payload opencodeErrorResponse
		if json.Unmarshal(raw, &payload) == nil && payload.Error.Message != "" {
			return nil, fmt.Errorf("opencode plan quota: HTTP %d %s: %s", resp.StatusCode, payload.Error.Type, payload.Error.Message)
		}
		return nil, fmt.Errorf("opencode plan quota: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var payload opencodeUsageResponse
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("opencode plan quota: decode response: %w", err)
	}
	return payload.toSnapshot(), nil
}

// toSnapshot 把三个窗口映射到统一的 key。缺失的窗口直接跳过, 不让界面出现一条空进度条。
func (r opencodeUsageResponse) toSnapshot() *Snapshot {
	windows := make([]Window, 0, 3)
	for _, item := range []struct {
		key    WindowKey
		bucket opencodeBucket
	}{
		{WindowFiveHour, r.Usage.Rolling},
		{WindowWeekly, r.Usage.Weekly},
		{WindowMonthly, r.Usage.Monthly},
	} {
		if item.bucket.Percent == nil {
			continue
		}
		percent := *item.bucket.Percent
		if percent < 0 {
			percent = 0
		}
		if percent > 100 {
			percent = 100
		}
		windows = append(windows, Window{
			Key:     item.key,
			Percent: percent,
			ResetAt: parseOpencodeReset(item.bucket.ResetsAt),
		})
	}
	return &Snapshot{Windows: windows}
}

// parseOpencodeReset 解析 ISO 8601 重置时刻; 解析不了按"未排定重置"处理,
// 让界面只丢倒计时而不整块失败。
func parseOpencodeReset(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return 0
	}
	return parsed.Unix()
}
