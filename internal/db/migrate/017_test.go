package migrate

import (
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

// TestMigrateStatsSpeedSampleReset 验证旧口径速度样本被清零, 其他统计字段不受影响。
func TestMigrateStatsSpeedSampleReset(t *testing.T) {
	db := openMigrationTestDB(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.StatsDaily{}); err != nil {
		t.Fatalf("AutoMigrate() error = %v", err)
	}

	if err := db.Create(&model.Channel{
		ID: 1, ChannelConfig: model.ChannelConfig{Name: "sampled", BaseURL: "http://up"},
		StatsMetrics: model.StatsMetrics{
			OutputToken: 5000, SpeedDurationSum: 3000, SpeedOutputToken: 8888,
			DurationSum: 4000, DurationCount: 3, RequestSuccess: 4,
		},
	}).Error; err != nil {
		t.Fatalf("create channel: %v", err)
	}

	if err := migrateStatsSpeedSampleReset(db); err != nil {
		t.Fatalf("migrateStatsSpeedSampleReset() error = %v", err)
	}

	var got model.Channel
	if err := db.First(&got, 1).Error; err != nil {
		t.Fatalf("load channel: %v", err)
	}
	if got.SpeedDurationSum != 0 || got.SpeedOutputToken != 0 {
		t.Fatalf("speed sample = %d/%d, want reset 0/0", got.SpeedDurationSum, got.SpeedOutputToken)
	}
	if got.OutputToken != 5000 || got.DurationSum != 4000 || got.RequestSuccess != 4 {
		t.Fatalf("other stats changed: output=%d duration=%d success=%d", got.OutputToken, got.DurationSum, got.RequestSuccess)
	}
}
