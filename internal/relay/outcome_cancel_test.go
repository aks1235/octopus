package relay

import (
	"testing"
	"time"
)

// TestClientCancelCountsAgainstChannel 覆盖取消记账的判定:
// 已吐过内容的取消归客户端, 不计渠道失败; 没吐内容且跑够 outcomeMinElapsed 的才算上游没响应。
// firstValidAt 是请求级只设一次, 故落在本轮之前的值不能被当成"本轮吐过内容"。
func TestClientCancelCountsAgainstChannel(t *testing.T) {
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)

	cases := []struct {
		name         string
		roundStarted time.Time
		firstValidAt time.Time
		now          time.Time
		want         bool
	}{
		{"已吐内容后取消, 不计", base, base.Add(2 * time.Second), base.Add(60 * time.Second), false},
		{"未吐内容且跑满 60 秒, 计", base, time.Time{}, base.Add(60 * time.Second), true},
		{"未吐内容且刚好 10 秒, 计", base, time.Time{}, base.Add(outcomeMinElapsed), true},
		{"未吐内容但只跑 3 秒, 不计", base, time.Time{}, base.Add(3 * time.Second), false},
		{"首帧来自更早轮次, 不计入本轮, 仍按耗时判断", base, base.Add(-30 * time.Second), base.Add(60 * time.Second), true},
		{"非流式无首帧信号, 跑满则计", base, time.Time{}, base.Add(30 * time.Second), true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := clientCancelCountsAgainstChannel(c.roundStarted, c.firstValidAt, c.now); got != c.want {
				t.Fatalf("clientCancelCountsAgainstChannel() = %v, want %v", got, c.want)
			}
		})
	}
}
