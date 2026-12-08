package task

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// 公益成员的间隔必须落在 6–12 小时: 短于 6 小时会把探测频率翻倍,
// 长于 12 小时则拉长判死结论的保鲜期, 让死成员在结论失效前一直占着位置。
func TestNextProbeAt_communityWithinInterval(t *testing.T) {
	now := time.Now()
	for i := 0; i < 500; i++ {
		next := time.Unix(nextProbeAt(now), 0)
		gap := next.Sub(now)
		if gap < probeIntervalMin || gap >= probeIntervalMax {
			t.Fatalf("nextProbeAt(gap) = %v, want [%v, %v)", gap, probeIntervalMin, probeIntervalMax)
		}
	}
}

// 没排过期的成员要按主键铺开, 而不是"立刻到期":
// 否则进程一启动, 二百多个成员同时到期, 又回到一次性全量开打。
func TestProbeDueAt_spreadsUnseenItems(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "probe-schedule.db"), false); err != nil {
		t.Fatalf("InitDB() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	resetProbeScheduleForTest()
	t.Cleanup(resetProbeScheduleForTest)

	now := time.Now().Unix()
	for _, itemID := range []int{1, 7, 43200, 99999} {
		dueAt := probeDueAt(itemID, now)
		if dueAt < now || dueAt >= now+probeScheduleSpreadSeconds {
			t.Fatalf("item %d 初始到期偏移 = %d, want [0, %d)", itemID, dueAt-now, probeScheduleSpreadSeconds)
		}
		// 已排期的成员再问一次必须得到同一时刻: 铺开是确定性的, 不能每次扫描重新掷骰子。
		if again := probeDueAt(itemID, now); again != dueAt {
			t.Fatalf("item %d 两次读取不一致: %d != %d", itemID, again, dueAt)
		}
	}
}

// 空库跑一次人工全量轮: 没有分组时直接收尾, 不 panic 也不留残留的运行标记。
func TestRunGroupProbeRound_emptyDB(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "probe-round.db"), false); err != nil {
		t.Fatalf("InitDB() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if got := RunGroupProbeRound(); got != 0 {
		t.Fatalf("RunGroupProbeRound() = %d, want 0", got)
	}
	if probeRoundRunning.Load() {
		t.Fatal("probeRoundRunning still true after round")
	}
	status := ProbeStatusSnapshot()
	if status.ManualRunning {
		t.Fatal("status.ManualRunning still true after round")
	}
	if status.LastFinishedAt == 0 {
		t.Fatal("status.LastFinishedAt not set after round")
	}
}

// resetProbeScheduleForTest 清空内存排期, 供测试隔离使用。
func resetProbeScheduleForTest() {
	probeScheduleMu.Lock()
	probeSchedule = make(map[int]int64)
	probeScheduleMu.Unlock()
}

// 官方渠道不参与定时探测: 每次探测都消耗真实额度, 失败又不会自愈。
// 不可用成员(渠道或凭据被禁用)同样跳过: 探了只会得到 unavailable。
// 渠道查不到按非官方处理, 交给探测自己报错。
func TestAutoProbeSkip(t *testing.T) {
	available := model.GroupItem{Available: true}
	unavailable := model.GroupItem{Available: false}
	official := model.Channel{ChannelConfig: model.ChannelConfig{Official: true}}
	community := model.Channel{ChannelConfig: model.ChannelConfig{Official: false}}

	cases := []struct {
		name    string
		item    model.GroupItem
		channel model.Channel
		err     error
		want    bool
	}{
		{"普通成员", available, community, nil, false},
		{"官方成员", available, official, nil, true},
		{"被禁用的成员", unavailable, community, nil, true},
		{"渠道查不到", available, model.Channel{}, errors.New("not found"), false},
	}
	for _, tc := range cases {
		if got := autoProbeSkip(tc.item, tc.channel, tc.err); got != tc.want {
			t.Fatalf("%s: autoProbeSkip = %v, want %v", tc.name, got, tc.want)
		}
	}
}
