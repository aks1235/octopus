package relay

import (
	"errors"
	"math"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

// resetOutcomes 清空全局窗口, 避免用例之间互相污染。
func resetOutcomes(t *testing.T) {
	t.Helper()
	resetOutcomeWindow()
	t.Cleanup(resetOutcomeWindow)
}

// outcomeRate 读某个授权当前的失败率, 用例内断言用。
func outcomeRate(grantID int) float64 {
	outcomeMu.Lock()
	defer outcomeMu.Unlock()
	return outcomes[grantID].rate()
}

func almostEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

// TestGrantOutcome_rate 锁定平滑失败率的口径: 无记录中性、一次失败即沉、一次成功即浮。
func TestGrantOutcome_rate(t *testing.T) {
	tests := []struct {
		name   string
		failed []bool // true 表示记一次失败
		want   float64
	}{
		{name: "无记录取中性", failed: nil, want: 0.5},
		{name: "一次失败", failed: []bool{true}, want: 2.0 / 3.0},
		{name: "一次成功", failed: []bool{false}, want: 1.0 / 3.0},
		{name: "三次失败", failed: []bool{true, true, true}, want: 4.0 / 5.0},
		{name: "两次失败一次成功", failed: []bool{true, true, false}, want: 3.0 / 5.0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			outcome := &grantOutcome{}
			for _, failed := range tc.failed {
				outcome.record(failed)
			}
			if got := outcome.rate(); !almostEqual(got, tc.want) {
				t.Fatalf("rate() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestGrantOutcome_rollsWindow 验证窗口满了之后按先进先出滚动, 老记录被挤出去。
func TestGrantOutcome_rollsWindow(t *testing.T) {
	outcome := &grantOutcome{}
	for i := 0; i < outcomeWindow; i++ {
		outcome.record(true)
	}
	if outcome.count != outcomeWindow {
		t.Fatalf("count = %d, want %d", outcome.count, outcomeWindow)
	}
	if got := outcome.rate(); !almostEqual(got, 17.0/18.0) {
		t.Fatalf("满窗全失败 rate() = %v, want %v", got, 17.0/18.0)
	}

	// 再记一次成功: 挤掉最旧的一个失败, 成功率仍远未恢复。
	outcome.record(false)
	if outcome.count != outcomeWindow {
		t.Fatalf("滚动后 count = %d, want %d", outcome.count, outcomeWindow)
	}
	if got := outcome.rate(); !almostEqual(got, 16.0/18.0) {
		t.Fatalf("滚动一次 rate() = %v, want %v", got, 16.0/18.0)
	}
}

// TestOrderByOutcome_ordersByRate 验证失败率低的排在前面。
func TestOrderByOutcome_ordersByRate(t *testing.T) {
	resetOutcomes(t)
	items := []model.GroupItem{
		{ID: 1, ChannelGrantID: 101},
		{ID: 2, ChannelGrantID: 102},
		{ID: 3, ChannelGrantID: 103},
	}
	for i := 0; i < 4; i++ {
		RecordGrantOutcome(101, false) // 稳定: 1/6
	}
	for i := 0; i < 4; i++ {
		RecordGrantOutcome(102, true) // 很差: 5/6
	}
	// 103 无记录: 0.5

	got := orderByOutcome(items)
	// 103 无记录(count=0 < 预热阈值), 按预热规则排最前先试跑; 之后才是按失败率: 101 稳定, 102 很差。
	want := []int{3, 1, 2}
	for i := range want {
		if got[i].ID != want[i] {
			t.Fatalf("排序结果 = %+v, want 顺序 %v", idsOf(got), want)
		}
	}
	// 不能改动调用方的切片: 分组每轮重读, 原地排序会污染本次请求的游标定位。
	if items[0].ID != 1 {
		t.Fatalf("原切片被修改: %+v", idsOf(items))
	}
}

// TestOrderByOutcome_keepsManualOrderOnTie 验证同率成员保持人工优先级顺序。
func TestOrderByOutcome_keepsManualOrderOnTie(t *testing.T) {
	resetOutcomes(t)
	items := []model.GroupItem{
		{ID: 1, ChannelGrantID: 201},
		{ID: 2, ChannelGrantID: 202},
		{ID: 3, ChannelGrantID: 203},
	}
	got := orderByOutcome(items)
	for i := range items {
		if got[i].ID != items[i].ID {
			t.Fatalf("同率时顺序被打乱: %v", idsOf(got))
		}
	}
}

// TestChannelOutcomeCountable 锁定"哪些失败算渠道的责任"。
//
// 口径是黑名单: 默认算, 只排除客户端主动断开、本地配置错误、以及请求本身非法这三类。
// 用例特意保留上游的真实文案形态(responded / with status), 白名单时代正是因为只测了
// 一种措辞("upstream 429"), 线上换措辞后才整类漏记。
func TestChannelOutcomeCountable(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		emptyAnswer bool
		want        bool
	}{
		{name: "空正文算", err: nil, emptyAnswer: true, want: true},
		{name: "500 算", err: errors.New("upstream 500 Internal Server Error: {}"), want: true},
		{name: "503 算", err: errors.New("upstream 503 Service Unavailable"), want: true},
		{name: "429 算(短文案)", err: errors.New("upstream 429 Too Many Requests"), want: true},
		{name: "429 算(responded 文案)", err: errors.New(`upstream responded 429 Too Many Requests: {"error":{"message":"rate limit"}}`), want: true},
		{name: "429 算(with status 文案)", err: errors.New("POST - https://hub.example/v1/chat/completions with status 429 Too Many Requests"), want: true},
		{name: "401 算", err: errors.New("upstream 401 Unauthorized"), want: true},
		{name: "403 算", err: errors.New("upstream 403 Forbidden"), want: true},
		{name: "404 算(模型不存在是渠道差异)", err: errors.New("upstream 404 Not Found"), want: true},
		{name: "超时算", err: errors.New("upstream non-stream response timeout"), want: true},
		{name: "连接失败算", err: errors.New(`Post "https://x": dial tcp: connection refused`), want: true},
		{name: "上游断流算", err: errors.New("upstream stream ended before first event"), want: true},
		{name: "没见过的新文案默认算", err: errors.New("some brand new upstream failure wording"), want: true},
		{name: "400 参数错不算", err: errors.New("upstream responded 400 Bad Request: invalid parameter"), want: false},
		{name: "422 一律算(含参数错文案)", err: errors.New("POST - https://x with status 422 Unprocessable Entity: messages is required"), want: true},
		{name: "400 没见过的文案默认算", err: errors.New("upstream responded 400 Bad Request: something odd"), want: true},
		{name: "422 模型不存在算", err: errors.New(`upstream responded 422 Unprocessable Entity: {"error":{"message":"model not found: deepseek-v4.1-flash:1017 (dynamic channel binding resolved no channels)"}}`), want: true},
		{name: "422 无可用通道算", err: errors.New(`upstream responded 422: no available channel for this model`), want: true},
		{name: "400 额度耗尽算", err: errors.New(`upstream responded 400: {"error":{"message":"insufficient_credits"}}`), want: true},
		{name: "本地参数覆盖不算", err: errors.New("invalid channel parameter override: bad json"), want: false},
		{name: "客户端取消不算", err: errors.New("context canceled"), want: false},
		{name: "空错误不算", err: nil, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := channelOutcomeCountable(tc.err, tc.emptyAnswer); got != tc.want {
				t.Fatalf("channelOutcomeCountable(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestRecordOutcomeOnce_onePerRequest 验证同一请求内同一渠道只记一格。
func TestRecordOutcomeOnce_onePerRequest(t *testing.T) {
	resetOutcomes(t)
	recorded := make(map[int]struct{})
	recordOutcomeOnce(recorded, 301, true)
	recordOutcomeOnce(recorded, 301, true) // 重试, 不重复记
	recordOutcomeOnce(recorded, 301, false)

	if got := outcomeRate(301); !almostEqual(got, 2.0/3.0) {
		t.Fatalf("同一请求记了多格: rate() = %v, want %v", got, 2.0/3.0)
	}
	// 下一个请求是新的 map, 可以再记。
	recordOutcomeOnce(make(map[int]struct{}), 301, false)
	if got := outcomeRate(301); !almostEqual(got, 2.0/4.0) {
		t.Fatalf("跨请求应继续累计: rate() = %v, want %v", got, 2.0/4.0)
	}
}

func idsOf(items []model.GroupItem) []int {
	ids := make([]int, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	return ids
}

// TestOrderByOutcome_warmsUpNewMembers 锁定预热规则: 样本不足的成员先试跑, 攒够样本后回到失败率排序。
// 没有这条, 新成员只有一两次记录, 平滑后失败率偏高就一直排末尾, 永远拿不到流量, 也就永远攒不满样本。
func TestOrderByOutcome_warmsUpNewMembers(t *testing.T) {
	resetOutcomes(t)
	items := []model.GroupItem{
		{ID: 1, ChannelGrantID: 401},
		{ID: 2, ChannelGrantID: 402},
	}
	for i := 0; i < outcomeWindow; i++ {
		RecordGrantOutcome(401, false) // 满窗全成功, 失败率 1/18
	}
	RecordGrantOutcome(402, false) // 只跑过一次: 失败率 1/3, 但样本不足

	if got := orderByOutcome(items); got[0].ID != 2 {
		t.Fatalf("样本不足的成员应先试跑, 实际顺序 %v", idsOf(got))
	}

	// 补到预热阈值: 1/5 仍高于 1/18, 回到失败率排序。
	RecordGrantOutcome(402, false)
	RecordGrantOutcome(402, false)
	if got := orderByOutcome(items); got[0].ID != 1 {
		t.Fatalf("样本足够后应回到失败率排序, 实际顺序 %v", idsOf(got))
	}
}
