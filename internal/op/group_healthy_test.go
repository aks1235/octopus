package op

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// TestGroupHealthyMemberCountAndListModel 验证不可用分组的判定口径与 /v1/models 过滤:
// 口径与界面卡片「可用 X/Y」一致 —— 渠道与凭据均启用且探测未判死; 判死结论过期后仍不算可用。
func TestGroupHealthyMemberCountAndListModel(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "group-healthy.db"), false); err != nil {
		t.Fatalf("InitDB() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := time.Now().Unix()
	engine := db.GetDB()
	// 渠道 1 启用, 渠道 2 停用; 凭据 1 启用, 凭据 2 启用(所属渠道停用), 凭据 3 停用。
	if err := engine.Create(&model.Channel{ID: 1, ChannelConfig: model.ChannelConfig{Name: "c1", BaseURL: "http://upstream"}}).Error; err != nil {
		t.Fatalf("create channel 1: %v", err)
	}
	if err := engine.Create(&model.Channel{ID: 2, ChannelConfig: model.ChannelConfig{Name: "c2", BaseURL: "http://upstream"}}).Error; err != nil {
		t.Fatalf("create channel 2: %v", err)
	}
	// Enabled 带 gorm default:true, 零值 false 在 INSERT 时会被默认值覆盖, 停用须显式 UPDATE。
	if err := engine.Model(&model.Channel{}).Where("id = ?", 2).Update("enabled", false).Error; err != nil {
		t.Fatalf("disable channel 2: %v", err)
	}
	for _, key := range []model.ChannelKey{
		{ID: 1, ChannelID: 1, ChannelKeyConfig: model.ChannelKeyConfig{Name: "k1", Key: "sk-1"}},
		{ID: 2, ChannelID: 2, ChannelKeyConfig: model.ChannelKeyConfig{Name: "k2", Key: "sk-2"}},
		{ID: 3, ChannelID: 1, ChannelKeyConfig: model.ChannelKeyConfig{Name: "k3", Key: "sk-3"}},
	} {
		if err := engine.Create(&key).Error; err != nil {
			t.Fatalf("create key %d: %v", key.ID, err)
		}
	}
	if err := engine.Model(&model.ChannelKey{}).Where("id = ?", 3).Update("enabled", false).Error; err != nil {
		t.Fatalf("disable key 3: %v", err)
	}
	for _, m := range []model.ChannelModel{
		{ID: 1, ChannelID: 1, Name: "m-ok"},
		{ID: 2, ChannelID: 1, Name: "m-dead"},
		{ID: 3, ChannelID: 1, Name: "m-dead-expired"},
		{ID: 4, ChannelID: 2, Name: "m-channel-disabled"},
		{ID: 5, ChannelID: 1, Name: "m-key-disabled"},
	} {
		if err := engine.Create(&m).Error; err != nil {
			t.Fatalf("create model %d: %v", m.ID, err)
		}
	}
	for _, grant := range []model.ChannelGrant{
		{ID: 1, ChannelModelID: 1, ChannelKeyID: 1, Protocols: model.ProtocolOpenAIChatCompletion, ProbeStatus: ProbeStatusOK, ProbeAt: now},
		{ID: 2, ChannelModelID: 2, ChannelKeyID: 1, Protocols: model.ProtocolOpenAIChatCompletion, ProbeStatus: ProbeStatusDead, ProbeAt: now},
		// 判死已过期: 选路会重新尝试, 但卡片口径仍不算可用, 因此该组仍是不可用分组。
		{ID: 3, ChannelModelID: 3, ChannelKeyID: 1, Protocols: model.ProtocolOpenAIChatCompletion, ProbeStatus: ProbeStatusDead, ProbeAt: now - ProbeDeadTTLSeconds - 60},
		{ID: 4, ChannelModelID: 4, ChannelKeyID: 2, Protocols: model.ProtocolOpenAIChatCompletion},
		{ID: 5, ChannelModelID: 5, ChannelKeyID: 3, Protocols: model.ProtocolOpenAIChatCompletion},
	} {
		if err := engine.Create(&grant).Error; err != nil {
			t.Fatalf("create grant %d: %v", grant.ID, err)
		}
	}
	groups := []model.Group{
		{ID: 1, Name: "g-healthy", Mode: model.GroupModeFailover, RelayConfig: model.DefaultGroupRelayConfig(),
			Items: []model.GroupItem{{GroupID: 1, ChannelGrantID: 1, Priority: 1}}},
		{ID: 2, Name: "g-dead", Mode: model.GroupModeFailover, RelayConfig: model.DefaultGroupRelayConfig(),
			Items: []model.GroupItem{{GroupID: 2, ChannelGrantID: 2, Priority: 1}, {GroupID: 2, ChannelGrantID: 3, Priority: 2}}},
		{ID: 3, Name: "g-disabled", Mode: model.GroupModeFailover, RelayConfig: model.DefaultGroupRelayConfig(),
			Items: []model.GroupItem{{GroupID: 3, ChannelGrantID: 4, Priority: 1}, {GroupID: 3, ChannelGrantID: 5, Priority: 2}}},
		{ID: 4, Name: "g-empty", Mode: model.GroupModeManual, RelayConfig: model.DefaultGroupRelayConfig()},
	}
	for i := range groups {
		if err := engine.Create(&groups[i]).Error; err != nil {
			t.Fatalf("create group %d: %v", groups[i].ID, err)
		}
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache() error = %v", err)
	}

	wantCounts := map[int]int{1: 1, 2: 0, 3: 0, 4: 0}
	for id, want := range wantCounts {
		group, err := GroupGet(id)
		if err != nil {
			t.Fatalf("GroupGet(%d) error = %v", id, err)
		}
		if got := GroupHealthyMemberCount(group); got != want {
			t.Fatalf("GroupHealthyMemberCount(%d) = %d, want %d", id, got, want)
		}
	}
	// /v1/models 与 API Key 候选同源: 只有存在可用成员的分组对外声明。
	models := GroupListModel()
	if len(models) != 1 || models[0] != "g-healthy" {
		t.Fatalf("GroupListModel() = %v, want [g-healthy]", models)
	}
}
