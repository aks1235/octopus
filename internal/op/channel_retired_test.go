package op

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// seedRetiredTestDB 建一个最小渠道: 单渠道单凭据, 两个模型各带统计, 两个授权。
// 全局 model_filter 预置为 "embed", 供按过滤器清理的用例命中, 不影响任何不含 embed 的模型。
func seedRetiredTestDB(t *testing.T) {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "channel-retired-test.db"), false); err != nil {
		t.Fatalf("InitDB() error = %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})

	if err := db.GetDB().Create(&model.Setting{Key: model.SettingKeyModelFilter, Value: "embed"}).Error; err != nil {
		t.Fatalf("seed model filter setting: %v", err)
	}
	if err := db.GetDB().Create(&model.Channel{
		ID:            1,
		ChannelConfig: model.ChannelConfig{Name: "chan-a", BaseURL: "http://upstream-a"},
	}).Error; err != nil {
		t.Fatalf("create channel: %v", err)
	}
	if err := db.GetDB().Create(&model.ChannelKey{
		ID: 1, ChannelID: 1, ChannelKeyConfig: model.ChannelKeyConfig{Name: "key-a", Key: "sk-a"},
	}).Error; err != nil {
		t.Fatalf("create channel key: %v", err)
	}
	for _, channelModel := range []model.ChannelModel{
		{ID: 1, ChannelID: 1, Name: "gpt-4o", StatsMetrics: model.StatsMetrics{InputToken: 100, OutputToken: 40, InputCost: 1.5, RequestSuccess: 3}},
		{ID: 2, ChannelID: 1, Name: "claude-3", StatsMetrics: model.StatsMetrics{InputToken: 20, RequestSuccess: 1}},
	} {
		if err := db.GetDB().Create(&channelModel).Error; err != nil {
			t.Fatalf("create channel model %s: %v", channelModel.Name, err)
		}
	}
	for _, grant := range []model.ChannelGrant{
		{ID: 1, ChannelModelID: 1, ChannelKeyID: 1, Protocols: model.ProtocolOpenAIChatCompletion},
		{ID: 2, ChannelModelID: 2, ChannelKeyID: 1, Protocols: model.ProtocolOpenAIChatCompletion},
	} {
		if err := db.GetDB().Create(&grant).Error; err != nil {
			t.Fatalf("create channel grant %d: %v", grant.ID, err)
		}
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache() error = %v", err)
	}
}

// loadRetiredArchive 读回指定渠道与模型的归档行; 不存在时返回 nil 与错误。
func loadRetiredArchive(channelID int, name string) (model.ChannelModelRetired, error) {
	var archive model.ChannelModelRetired
	err := db.GetDB().Where("channel_id = ? AND name = ?", channelID, name).First(&archive).Error
	return archive, err
}

// TestChannelModelReconcile_archivesRemovedModelStats 锁定 AC1:
// 上游清单不再包含的模型被物理删除, 但统计先被并进归档账本, 金额/词元/次数一项不丢。
func TestChannelModelReconcile_archivesRemovedModelStats(t *testing.T) {
	seedRetiredTestDB(t)

	// key-a 本轮只报 claude-3: gpt-4o 属"上游已下架", 应连同授权删除并归档。
	if err := ChannelModelReconcile(context.Background(), 1, "key-a",
		[]model.ChannelFetchModel{{Name: "claude-3", Protocols: model.ProtocolOpenAIChatCompletion}}); err != nil {
		t.Fatalf("ChannelModelReconcile() error = %v", err)
	}

	if err := db.GetDB().Where("channel_id = ? AND name = ?", 1, "gpt-4o").
		First(&model.ChannelModel{}).Error; err == nil {
		t.Fatal("gpt-4o 应从 channel_models 中删除")
	}

	archive, err := loadRetiredArchive(1, "gpt-4o")
	if err != nil {
		t.Fatalf("load archive: %v", err)
	}
	if archive.InputToken != 100 || archive.OutputToken != 40 || archive.RequestSuccess != 3 {
		t.Fatalf("归档统计 = %+v, 期望 input=100 output=40 success=3", archive.StatsMetrics)
	}
	if archive.InputCost != 1.5 {
		t.Fatalf("归档金额 = %v, 期望 1.5", archive.InputCost)
	}
	if archive.RetiredTimes != 1 || archive.RetiredAt == 0 {
		t.Fatalf("下线标记 = times:%d at:%d, 期望 times=1 且 at 非 0", archive.RetiredTimes, archive.RetiredAt)
	}

	// 仍在上游清单里的模型不应产生归档行。
	if _, err := loadRetiredArchive(1, "claude-3"); err == nil {
		t.Fatal("claude-3 仍在线, 不应有归档行")
	}
}

// TestChannelModelReconcile_accumulatesRepeatedRetirement 锁定 AC2:
// 同名模型反复上下线时, 归档按 (渠道, 模型名) 累加, 不覆盖前一次的账。
func TestChannelModelReconcile_accumulatesRepeatedRetirement(t *testing.T) {
	seedRetiredTestDB(t)
	ctx := context.Background()
	claudeOnly := []model.ChannelFetchModel{{Name: "claude-3", Protocols: model.ProtocolOpenAIChatCompletion}}

	// 第一次下线: 归档 100。
	if err := ChannelModelReconcile(ctx, 1, "key-a", claudeOnly); err != nil {
		t.Fatalf("first reconcile: %v", err)
	}

	// 模型重新上线: 新行统计从 0 起算。
	if err := ChannelModelReconcile(ctx, 1, "key-a", append(claudeOnly,
		model.ChannelFetchModel{Name: "gpt-4o", Protocols: model.ProtocolOpenAIChatCompletion})); err != nil {
		t.Fatalf("re-online reconcile: %v", err)
	}
	var revived model.ChannelModel
	if err := db.GetDB().Where("channel_id = ? AND name = ?", 1, "gpt-4o").First(&revived).Error; err != nil {
		t.Fatalf("load revived model: %v", err)
	}
	if revived.ID == 1 {
		t.Fatal("重新上线的模型应是新行, 不复用已删行的主键")
	}
	if revived.InputToken != 0 {
		t.Fatalf("重新上线的模型统计 = %d, 期望从 0 起算", revived.InputToken)
	}

	// 模拟新一轮调用: 统计累加 50, 缓存与库内都更新(归档优先读缓存, 见 archiveRetiredModels)。
	if err := db.GetDB().Model(&model.ChannelModel{}).Where("id = ?", revived.ID).
		Update("input_token", 50).Error; err != nil {
		t.Fatalf("update revived model stats: %v", err)
	}
	cached, ok := channelModelCache.Get(revived.ID)
	if !ok {
		t.Fatalf("revived model %d 不在缓存里", revived.ID)
	}
	cached.InputToken = 50
	channelModelCache.Set(revived.ID, cached)

	// 第二次下线: 归档累加为 150, 下线次数为 2。
	if err := ChannelModelReconcile(ctx, 1, "key-a", claudeOnly); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	archive, err := loadRetiredArchive(1, "gpt-4o")
	if err != nil {
		t.Fatalf("load archive: %v", err)
	}
	if archive.InputToken != 150 {
		t.Fatalf("累加后输入词元 = %d, 期望 150", archive.InputToken)
	}
	if archive.RetiredTimes != 2 {
		t.Fatalf("下线次数 = %d, 期望 2", archive.RetiredTimes)
	}
}

// TestChannelStatsList_includesRetiredModels 锁定 AC3:
// 渠道统计把归档行合并进 models, 在线在前、已下线在后, 由 Retired 标记区分。
func TestChannelStatsList_includesRetiredModels(t *testing.T) {
	seedRetiredTestDB(t)

	if err := ChannelModelReconcile(context.Background(), 1, "key-a",
		[]model.ChannelFetchModel{{Name: "claude-3", Protocols: model.ProtocolOpenAIChatCompletion}}); err != nil {
		t.Fatalf("ChannelModelReconcile() error = %v", err)
	}

	var stats model.ChannelStats
	found := false
	for _, item := range ChannelStatsList() {
		if item.ChannelID == 1 {
			stats, found = item, true
		}
	}
	if !found {
		t.Fatal("ChannelStatsList() 不含渠道 1")
	}
	if len(stats.Models) != 2 {
		t.Fatalf("模型条数 = %d, 期望 2(1 在线 + 1 已下线)", len(stats.Models))
	}
	if stats.Models[0].ModelName != "claude-3" || stats.Models[0].Retired {
		t.Fatalf("首条 = %+v, 期望在线的 claude-3", stats.Models[0])
	}
	retired := stats.Models[1]
	if retired.ModelName != "gpt-4o" || !retired.Retired || retired.RetiredAt == 0 {
		t.Fatalf("次条 = %+v, 期望已下线的 gpt-4o", retired)
	}
	if retired.InputToken != 100 || retired.RequestSuccess != 3 {
		t.Fatalf("已下线行统计 = %+v, 期望沿用下线前的累计", retired.StatsMetrics)
	}
}

// TestChannelModelsPruneByFilter_archives 锁定 AC4:
// 按全局过滤器清理存量与对账删除同口径, 账同样进归档, 不因人工清理而丢历史。
func TestChannelModelsPruneByFilter_archives(t *testing.T) {
	seedRetiredTestDB(t)

	embed := model.ChannelModel{
		ID: 3, ChannelID: 1, Name: "text-embedding-3",
		StatsMetrics: model.StatsMetrics{InputToken: 7, RequestSuccess: 2},
	}
	if err := db.GetDB().Create(&embed).Error; err != nil {
		t.Fatalf("create embed model: %v", err)
	}
	if err := db.GetDB().Create(&model.ChannelGrant{
		ID: 3, ChannelModelID: 3, ChannelKeyID: 1, Protocols: model.ProtocolOpenAIChatCompletion,
	}).Error; err != nil {
		t.Fatalf("create embed grant: %v", err)
	}

	count, err := ChannelModelsPruneByFilter(context.Background())
	if err != nil {
		t.Fatalf("ChannelModelsPruneByFilter() error = %v", err)
	}
	if count != 1 {
		t.Fatalf("清理数量 = %d, 期望 1", count)
	}
	archive, err := loadRetiredArchive(1, "text-embedding-3")
	if err != nil {
		t.Fatalf("load archive: %v", err)
	}
	if archive.InputToken != 7 || archive.RequestSuccess != 2 {
		t.Fatalf("归档统计 = %+v, 期望 input=7 success=2", archive.StatsMetrics)
	}
}

// TestChannelDel_clearsRetiredArchives 锁定 AC5:
// 渠道删除后归档无归属, 随渠道一并清理, 不留孤儿账本行。
func TestChannelDel_clearsRetiredArchives(t *testing.T) {
	seedRetiredTestDB(t)

	if err := ChannelModelReconcile(context.Background(), 1, "key-a",
		[]model.ChannelFetchModel{{Name: "claude-3", Protocols: model.ProtocolOpenAIChatCompletion}}); err != nil {
		t.Fatalf("ChannelModelReconcile() error = %v", err)
	}
	if _, err := loadRetiredArchive(1, "gpt-4o"); err != nil {
		t.Fatalf("删除前应有归档行: %v", err)
	}

	if err := ChannelDel(1, context.Background()); err != nil {
		t.Fatalf("ChannelDel() error = %v", err)
	}
	if _, err := loadRetiredArchive(1, "gpt-4o"); err == nil {
		t.Fatal("渠道删除后归档行应一并清理")
	}
}
