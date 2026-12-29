package planquota

import (
	"path/filepath"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

// TestListSkipsDisabledChannels 验证首页额度列表不返回禁用渠道:
// 禁用后采集已停(见 op.ChannelPlanQuotaTargets), 继续展示只会让"尚未采集"/过期数据挂在首页。
// 2026-12-29 用户反馈驱动: 到期渠道禁用后首页仍显示额度卡片, 还得手动清空采集配置才能消失。
func TestListSkipsDisabledChannels(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "plan-quota-list.db"), false); err != nil {
		t.Fatalf("InitDB() error = %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})

	// 渠道 1 启用、渠道 2 禁用, 两者都配了采集且都有已落库的额度行;
	// 再造渠道 3 采集配置已清空但额度行残留, 覆盖 vendor 为空的既有过滤分支。
	// Enabled 带 gorm default:true, 零值 false 在 Create 时会被省略而落成 true, 故先建后改。
	for _, channel := range []model.Channel{
		{ID: 1, ChannelConfig: model.ChannelConfig{Name: "collecting", Enabled: true, PlanQuotaVendor: "volcengine"}},
		{ID: 2, ChannelConfig: model.ChannelConfig{Name: "disabled", Enabled: true, PlanQuotaVendor: "volcengine"}},
		{ID: 3, ChannelConfig: model.ChannelConfig{Name: "cleared", Enabled: true}},
	} {
		if err := db.GetDB().Create(&channel).Error; err != nil {
			t.Fatalf("create channel %d: %v", channel.ID, err)
		}
	}
	if err := db.GetDB().Model(&model.Channel{}).Where("id = ?", 2).Update("enabled", false).Error; err != nil {
		t.Fatalf("disable channel 2: %v", err)
	}
	for _, row := range []model.ChannelPlanQuota{
		{ChannelID: 1, Vendor: "volcengine", FetchedAt: 100, SyncedAt: 100},
		{ChannelID: 2, Vendor: "volcengine", FetchedAt: 100, SyncedAt: 100},
		{ChannelID: 3, Vendor: "volcengine", FetchedAt: 100, SyncedAt: 100},
	} {
		if err := db.GetDB().Create(&row).Error; err != nil {
			t.Fatalf("create plan quota row of channel %d: %v", row.ChannelID, err)
		}
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("InitCache() error = %v", err)
	}

	items, err := List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	got := make([]int, 0, len(items))
	for _, item := range items {
		got = append(got, item.ChannelID)
	}
	want := []int{1}
	if len(got) != len(want) {
		t.Fatalf("List() channel ids = %v, want %v: 禁用渠道(2)与清空采集的渠道(3)都不该出现在首页", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("List() channel ids = %v, want %v", got, want)
		}
	}
}
