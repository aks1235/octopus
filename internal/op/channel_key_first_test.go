package op

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// TestChannelKeyFirst 覆盖"每渠道一把 key"的选取口径: 跳过禁用行, 多条启用时取主键最小的一条,
// 没有可用凭据时明确返回 false。
//
// 这条口径服务于 OpenCode Go 的套餐额度采集: 上游额度是套餐级共享窗口, 换一把 key 查到的数字相同,
// 但两次刷新之间不该在两条凭据上跳来跳去。
func TestChannelKeyFirst(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "key-first-test.db"), false); err != nil {
		t.Fatalf("InitDB() error = %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})

	channels := []model.Channel{
		{ID: 1, ChannelConfig: model.ChannelConfig{Name: "with-keys", BaseURL: "http://a"}},
		{ID: 2, ChannelConfig: model.ChannelConfig{Name: "all-disabled", BaseURL: "http://b"}},
		{ID: 3, ChannelConfig: model.ChannelConfig{Name: "no-keys", BaseURL: "http://c"}},
	}
	for i := range channels {
		if err := db.GetDB().Create(&channels[i]).Error; err != nil {
			t.Fatalf("create channel %d: %v", channels[i].ID, err)
		}
	}

	keys := []model.ChannelKey{
		// 主键 11 禁用: 即使更早也不能选。
		{ID: 11, ChannelID: 1, ChannelKeyConfig: model.ChannelKeyConfig{Name: "disabled", Key: "sk-11"}},
		{ID: 12, ChannelID: 1, ChannelKeyConfig: model.ChannelKeyConfig{Name: "first-enabled", Key: "sk-12"}},
		{ID: 13, ChannelID: 1, ChannelKeyConfig: model.ChannelKeyConfig{Name: "second-enabled", Key: "sk-13"}},
		// 渠道 2 只有一条禁用凭据。
		{ID: 21, ChannelID: 2, ChannelKeyConfig: model.ChannelKeyConfig{Name: "only-disabled", Key: "sk-21"}},
	}
	for i := range keys {
		if err := db.GetDB().Create(&keys[i]).Error; err != nil {
			t.Fatalf("create channel key %d: %v", keys[i].ID, err)
		}
	}
	// 启停列带 gorm default:true, Create 时显式 false 会被默认值覆盖, 故建成后再改库禁用。
	if err := db.GetDB().Model(&model.ChannelKey{}).Where("id IN ?", []int{11, 21}).Update("enabled", false).Error; err != nil {
		t.Fatalf("disable keys: %v", err)
	}

	for _, channelID := range []int{1, 2, 3} {
		if err := reloadChannelChildren(context.Background(), channelID); err != nil {
			t.Fatalf("reloadChannelChildren(%d) error = %v", channelID, err)
		}
	}

	got, ok := ChannelKeyFirst(1)
	if !ok {
		t.Fatal("ChannelKeyFirst(1) ok = false, want true")
	}
	if got.Key != "sk-12" {
		t.Errorf("ChannelKeyFirst(1) key = %q, want sk-12 (lowest enabled id, disabled skipped)", got.Key)
	}

	if _, ok := ChannelKeyFirst(2); ok {
		t.Error("ChannelKeyFirst(2) ok = true, want false (only key is disabled)")
	}
	if _, ok := ChannelKeyFirst(3); ok {
		t.Error("ChannelKeyFirst(3) ok = true, want false (channel has no key)")
	}
	if _, ok := ChannelKeyFirst(404); ok {
		t.Error("ChannelKeyFirst(404) ok = true, want false (unknown channel)")
	}
}
