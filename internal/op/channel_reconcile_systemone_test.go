package op

import (
	"context"
	"slices"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// TestChannelModelReconcile_keepsSystemOneGrant 锁定 System One 授权的保位规则。
// 决策端点不出现在 /models 清单里, 探测结果推不出 System One 位: 若按探测重算, 人工勾的位会被冲掉,
// 只走决策的模型还会被误标成对话协议(chat 请求随后会来撞它并推进冷却)。
// 故含该位的已有授权原样保留, 其余 (模型 × 凭据) 组合仍按探测结果重建。
func TestChannelModelReconcile_keepsSystemOneGrant(t *testing.T) {
	seedReconcileTestDB(t)

	// gpt-4o / key-a 视为人工配置的决策授权, 上游 /models 仍会列出它。
	if err := db.GetDB().Model(&model.ChannelGrant{}).Where("id = ?", 1).
		Update("protocols", model.ProtocolTypeSafeSystemOne).Error; err != nil {
		t.Fatalf("update grant 1 protocols: %v", err)
	}

	fetched := []model.ChannelFetchModel{
		{Name: "gpt-4o", Protocols: model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse},
		{Name: "claude-3", Protocols: model.ProtocolOpenAIResponse},
	}
	if err := ChannelModelReconcile(context.Background(), 1, "key-a", fetched); err != nil {
		t.Fatalf("ChannelModelReconcile() error = %v", err)
	}

	// gpt-4o/key-a 保留 System One 位(未被重算成对话协议); claude-3/key-a 照常按探测位重建;
	// 其他凭据的授权不受影响。
	want := []grantRow{
		{modelName: "claude-3", keyName: "key-a", id: 2, protocols: model.ProtocolOpenAIResponse},
		{modelName: "claude-3", keyName: "key-b", id: 3, protocols: model.ProtocolOpenAIChatCompletion},
		{modelName: "gpt-4o", keyName: "key-a", id: 1, protocols: model.ProtocolTypeSafeSystemOne},
	}
	rows := loadGrantRows(t, 1)
	if len(rows) != len(want) {
		t.Fatalf("channel 1 grants = %+v, want %+v", rows, want)
	}
	for i, row := range rows {
		if row != want[i] {
			t.Fatalf("channel 1 grants = %+v, want %+v", rows, want)
		}
	}

	// 保位只作用于这一对: 上游不再列出的模型仍按存在性对账删除(glm-4.6 是孤立模型, 早已清掉)。
	if got, wantModels := loadModelNames(t, 1), []string{"claude-3", "gpt-4o"}; !slices.Equal(got, wantModels) {
		t.Fatalf("channel 1 models = %v, want %v", got, wantModels)
	}
}
