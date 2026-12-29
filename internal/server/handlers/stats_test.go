package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
)

// statsRankResponse 是 /stats/rank 响应 data 的解码形状, 与 op.StatsDailyRank 对齐。
type statsRankResponse struct {
	Available bool `json:"available"`
	Channels  []struct {
		ChannelID int    `json:"channel_id"`
		Name      string `json:"name"`
		model.StatsMetrics
	} `json:"channels"`
	Models []struct {
		Name string `json:"name"`
		model.StatsMetrics
	} `json:"models"`
}

// seedStatsHandlerDB 建独立测试库并灌两天的转发日志, 供排名端点做按日聚合断言。
func seedStatsHandlerDB(t *testing.T) {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "stats-handler-test.db"), false); err != nil {
		t.Fatalf("InitDB() error = %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})

	now := time.Now()
	dayA := now.AddDate(0, 0, -1).Truncate(24 * time.Hour).Add(10 * time.Hour) // 昨天上午, 保证落在昨天内
	dayB := now.AddDate(0, 0, -2).Truncate(24 * time.Hour).Add(10 * time.Hour) // 前天上午

	logs := []model.RelayLog{
		// 昨天渠道 alpha 两笔: 一成一败, 模型 gpt-4o。
		{ID: 101, Time: dayA.Unix(), ChannelId: 1, ChannelName: "alpha", RequestModelName: "gpt-4o",
			InputTokens: 100, OutputTokens: 10, Cost: 1.5},
		{ID: 102, Time: dayA.Unix() + 60, ChannelId: 1, ChannelName: "alpha", RequestModelName: "gpt-4o",
			InputTokens: 50, OutputTokens: 5, Cost: 0.5, Error: "boom"},
		// 昨天渠道 beta 一笔成功, 模型 claude-3。
		{ID: 103, Time: dayA.Unix() + 120, ChannelId: 2, ChannelName: "beta", RequestModelName: "claude-3",
			InputTokens: 200, OutputTokens: 20, Cost: 2.0},
		// 前天渠道 alpha 一笔成功: 不应混进昨天的聚合。
		{ID: 104, Time: dayB.Unix(), ChannelId: 1, ChannelName: "alpha", RequestModelName: "gpt-4o",
			InputTokens: 999, OutputTokens: 99, Cost: 9.9},
		// 今天一笔: date 缺省(=今天)时应命中。
		{ID: 105, Time: now.Unix(), ChannelId: 3, ChannelName: "gamma", RequestModelName: "gpt-4o",
			InputTokens: 7, OutputTokens: 1, Cost: 0.1},
	}
	if err := db.GetDB().CreateInBatches(&logs, 10).Error; err != nil {
		t.Fatalf("seed relay logs: %v", err)
	}

	if err := op.InitCache(); err != nil {
		t.Fatalf("InitCache() error = %v", err)
	}
	if err := op.UserInit(); err != nil {
		t.Fatalf("UserInit() error = %v", err)
	}
}

// doStatsRequest 复用共享测试引擎发 GET 请求, 把 data 字段解码到 out。
func doStatsRequest(t *testing.T, engine *gin.Engine, path string, out any) int {
	t.Helper()
	code, body := doOrderRequest(t, engine, http.MethodGet, path, nil)
	if out == nil {
		return code
	}
	data, err := json.Marshal(body["data"])
	if err != nil {
		t.Fatalf("marshal data: %v", err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		t.Fatalf("unmarshal data %q: %v", string(data), err)
	}
	return code
}

// TestStatsRank_aggregatesByDay 锁定按日聚合正确性: 两天日志互不串台, 各指标求和与成败计数正确。
func TestStatsRank_aggregatesByDay(t *testing.T) {
	seedStatsHandlerDB(t)
	engine := newOrderHandlerEngine(t)

	yesterday := time.Now().AddDate(0, 0, -1).Format("20060102")
	var rank statsRankResponse
	code := doStatsRequest(t, engine, fmt.Sprintf("/api/v1/stats/rank?date=%s", yesterday), &rank)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if !rank.Available {
		t.Fatalf("available = false, want true for a retained date")
	}

	if len(rank.Channels) != 2 {
		t.Fatalf("channels = %d, want 2 (前天那笔不得混入)", len(rank.Channels))
	}
	// 顺序按请求数倒序: alpha 2 笔在前。
	byName := map[string]int{}
	for i, ch := range rank.Channels {
		byName[ch.Name] = i
	}
	alpha := rank.Channels[byName["alpha"]]
	beta := rank.Channels[byName["beta"]]
	if alpha.ChannelID != 1 || alpha.RequestSuccess != 1 || alpha.RequestFailed != 1 ||
		alpha.InputToken != 150 || alpha.OutputToken != 15 || alpha.InputCost != 2.0 {
		t.Fatalf("alpha = %+v, want 1成功1失败/150/15/2.0", alpha)
	}
	if beta.ChannelID != 2 || beta.RequestSuccess != 1 || beta.RequestFailed != 0 ||
		beta.InputToken != 200 || beta.OutputToken != 20 {
		t.Fatalf("beta = %+v, want 1成功/200/20", beta)
	}

	if len(rank.Models) != 2 {
		t.Fatalf("models = %d, want 2", len(rank.Models))
	}
	byModel := map[string]int{}
	for i, m := range rank.Models {
		byModel[m.Name] = i
	}
	gpt := rank.Models[byModel["gpt-4o"]]
	if gpt.RequestSuccess != 1 || gpt.RequestFailed != 1 || gpt.InputToken != 150 {
		t.Fatalf("gpt-4o = %+v, want 前天那笔不计入", gpt)
	}

	// 前天: 只有 alpha 的一笔。
	dayBefore := time.Now().AddDate(0, 0, -2).Format("20060102")
	var rankB statsRankResponse
	if code := doStatsRequest(t, engine, fmt.Sprintf("/api/v1/stats/rank?date=%s", dayBefore), &rankB); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if len(rankB.Channels) != 1 || rankB.Channels[0].InputToken != 999 {
		t.Fatalf("dayB channels = %+v, want only alpha's 999-input row", rankB.Channels)
	}
}

// TestStatsRank_defaultsToToday 锁定 date 缺省语义: 不带参数即按今天聚合。
func TestStatsRank_defaultsToToday(t *testing.T) {
	seedStatsHandlerDB(t)
	engine := newOrderHandlerEngine(t)

	var rank statsRankResponse
	if code := doStatsRequest(t, engine, "/api/v1/stats/rank", &rank); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if !rank.Available || len(rank.Channels) != 1 || rank.Channels[0].Name != "gamma" {
		t.Fatalf("rank = %+v, want today's gamma only", rank)
	}
}

// TestStatsRank_availableBeyondRetention 锁定 R5 语义变更(有意变更):
// 统计永久化后 available 恒为 true(数据来源恒存在), 不再因整日超出 relay_log_keep_period 返回不可用;
// 该日尚无汇总行时回退实时聚合 relay_logs。
// (旧实现整日超出保留期即 available=false 且置空, 已随本任务移除, 断言按新语义更新。)
func TestStatsRank_availableBeyondRetention(t *testing.T) {
	seedStatsHandlerDB(t)
	engine := newOrderHandlerEngine(t)

	// 保留期收紧为 1 天: 前天整日落在保留期之外。
	if err := op.SettingSetInt(model.SettingKeyRelayLogKeepPeriod, 1); err != nil {
		t.Fatalf("set keep period: %v", err)
	}

	dayBefore := time.Now().AddDate(0, 0, -2).Format("20060102")
	var rank statsRankResponse
	if code := doStatsRequest(t, engine, fmt.Sprintf("/api/v1/stats/rank?date=%s", dayBefore), &rank); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if !rank.Available {
		t.Fatalf("available = false, want true (统计永久化后恒有数据来源)")
	}
	if rank.Channels == nil || rank.Models == nil {
		t.Fatalf("arrays must be non-nil, got channels=%v models=%v", rank.Channels == nil, rank.Models == nil)
	}
	// 该日日志仍在(本测试未跑清理), 回退实时聚合应读出前天的 alpha 999。
	if len(rank.Channels) != 1 || rank.Channels[0].Name != "alpha" || rank.Channels[0].InputToken != 999 {
		t.Fatalf("rank channels = %+v, want fallback alpha 999", rank.Channels)
	}

	// 保留期内的昨天同样可用。
	yesterday := time.Now().AddDate(0, 0, -1).Format("20060102")
	var retained statsRankResponse
	if code := doStatsRequest(t, engine, fmt.Sprintf("/api/v1/stats/rank?date=%s", yesterday), &retained); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if !retained.Available || len(retained.Channels) != 2 {
		t.Fatalf("retained rank = %+v, want available with 2 channels", retained)
	}
}

// TestStatsHourly_invalidDate 锁定 date 参数校验: 非法格式 400。
func TestStatsHourly_invalidDate(t *testing.T) {
	seedStatsHandlerDB(t)
	engine := newOrderHandlerEngine(t)

	if code := doStatsRequest(t, engine, "/api/v1/stats/hourly?date=2026-09-18", nil); code != http.StatusBadRequest {
		t.Fatalf("hourly status = %d, want 400", code)
	}
	if code := doStatsRequest(t, engine, "/api/v1/stats/rank?date=notadate", nil); code != http.StatusBadRequest {
		t.Fatalf("rank status = %d, want 400", code)
	}
	for _, days := range []string{"0", "-1", "abc", "9999"} {
		if code := doStatsRequest(t, engine, "/api/v1/stats/rank?days="+days, nil); code != http.StatusBadRequest {
			t.Fatalf("rank days=%s status = %d, want 400", days, code)
		}
	}
}

// TestStatsRank_rangeDays 锁定 days 多日窗口语义: 截止日往前 N 天(含今天实时 + 已折叠汇总 + 未折叠历史回退),
// 不混入窗口外或截止日之后的日志。
func TestStatsRank_rangeDays(t *testing.T) {
	seedStatsHandlerDB(t)
	engine := newOrderHandlerEngine(t)

	dayBefore := time.Now().AddDate(0, 0, -2).Format("20060102")
	// 只折叠前天进永久汇总表; 昨天不折叠(走回退), 今天走实时聚合。
	if err := op.StatsDailyRankFold(t.Context(), []string{dayBefore}); err != nil {
		t.Fatalf("fold dayBefore: %v", err)
	}

	var rank statsRankResponse
	// 截止昨天、days=2: 覆盖 [前天, 昨天], 不含今天。
	yesterday := time.Now().AddDate(0, 0, -1).Format("20060102")
	if code := doStatsRequest(t, engine, fmt.Sprintf("/api/v1/stats/rank?date=%s&days=2", yesterday), &rank); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if len(rank.Channels) != 2 {
		t.Fatalf("channels = %d, want 2 (alpha/beta, 不含今天的 gamma)", len(rank.Channels))
	}
	byName := map[string]model.StatsMetrics{}
	for _, ch := range rank.Channels {
		byName[ch.Name] = ch.StatsMetrics
	}
	// alpha = 前天折叠汇总(999/99, 1成功) + 昨天未折叠回退(150/15, 1成1败) = 1149/114, 2成1败。
	if got := byName["alpha"]; got.InputToken != 1149 || got.OutputToken != 114 ||
		got.RequestSuccess != 2 || got.RequestFailed != 1 || got.InputCost != 11.9 {
		t.Fatalf("alpha range = %+v, want 1149/114, 2成功1失败, cost 11.9", got)
	}
	if got := byName["beta"]; got.InputToken != 200 || got.OutputToken != 20 {
		t.Fatalf("beta range = %+v, want 200/20", got)
	}

	// 截止今天、days=7: 额外并入今天的实时日志。
	if code := doStatsRequest(t, engine, "/api/v1/stats/rank?days=7", &rank); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	byName = map[string]model.StatsMetrics{}
	modelByName := map[string]model.StatsMetrics{}
	for _, ch := range rank.Channels {
		byName[ch.Name] = ch.StatsMetrics
	}
	for _, m := range rank.Models {
		modelByName[m.Name] = m.StatsMetrics
	}
	if got := byName["gamma"]; got.InputToken != 7 || got.RequestSuccess != 1 {
		t.Fatalf("gamma in 7d range = %+v, want 7 input / 1 success", got)
	}
	if got := modelByName["gpt-4o"]; got.InputToken != 999+150+7 {
		t.Fatalf("gpt-4o 7d input = %d, want 1156", got.InputToken)
	}
}
