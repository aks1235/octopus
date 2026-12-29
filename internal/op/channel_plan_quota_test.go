package op

import (
	"path/filepath"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// TestChannelPlanQuotaTargetsSkipsDisabled 验证额度采集目标不含禁用渠道:
// 禁用即"这个渠道暂且不管了"(到期/失效场景), 继续采只会对死账号每轮落一条失败记录。
// 2026-12-29 用户反馈驱动: 禁用渠道后首页额度区块仍显示"尚未采集", 要求禁用即全套停。
func TestChannelPlanQuotaTargetsSkipsDisabled(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "plan-quota-targets.db"), false); err != nil {
		t.Fatalf("InitDB() error = %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})

	// 三个渠道: 1 启用且配了采集(应入选), 2 禁用但采集配置还在(不应入选), 3 启用但未配采集(不应入选)。
	// Enabled 带 gorm default:true, 零值 false 在 Create 时会被省略而落成 true, 故先建后改。
	for _, channel := range []model.Channel{
		{ID: 1, ChannelConfig: model.ChannelConfig{Name: "collecting", Enabled: true, PlanQuotaVendor: "volcengine"}},
		{ID: 2, ChannelConfig: model.ChannelConfig{Name: "disabled", Enabled: true, PlanQuotaVendor: "volcengine"}},
		{ID: 3, ChannelConfig: model.ChannelConfig{Name: "no-vendor", Enabled: true}},
	} {
		if err := db.GetDB().Create(&channel).Error; err != nil {
			t.Fatalf("create channel %d: %v", channel.ID, err)
		}
	}
	if err := db.GetDB().Model(&model.Channel{}).Where("id = ?", 2).Update("enabled", false).Error; err != nil {
		t.Fatalf("disable channel 2: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache() error = %v", err)
	}

	targets := ChannelPlanQuotaTargets()
	got := make([]int, 0, len(targets))
	for _, target := range targets {
		got = append(got, target.ID)
	}
	want := []int{1}
	if len(got) != len(want) {
		t.Fatalf("ChannelPlanQuotaTargets() = %v, want %v: 禁用渠道(2)与未配采集的渠道(3)都不该出现在采集目标里", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ChannelPlanQuotaTargets() = %v, want %v", got, want)
		}
	}
}
