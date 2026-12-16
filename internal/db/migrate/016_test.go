package migrate

import (
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

// TestMigrateStatsSpeedSampleNulls 验证输出速度两列的老行 NULL 被归零, 已有样本不被覆盖。
func TestMigrateStatsSpeedSampleNulls(t *testing.T) {
	db := openMigrationTestDB(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.StatsDaily{}); err != nil {
		t.Fatalf("AutoMigrate() error = %v", err)
	}

	if err := db.Create(&model.Channel{
		ID: 1, ChannelConfig: model.ChannelConfig{Name: "legacy", BaseURL: "http://up"},
	}).Error; err != nil {
		t.Fatalf("create legacy channel: %v", err)
	}
	if err := db.Exec("UPDATE channels SET speed_duration_sum = NULL, speed_output_token = NULL WHERE id = 1").Error; err != nil {
		t.Fatalf("set legacy nulls: %v", err)
	}
	if err := db.Create(&model.Channel{
		ID: 2, ChannelConfig: model.ChannelConfig{Name: "sampled", BaseURL: "http://up"},
		StatsMetrics: model.StatsMetrics{SpeedDurationSum: 3000, SpeedOutputToken: 8888},
	}).Error; err != nil {
		t.Fatalf("create sampled channel: %v", err)
	}

	if err := migrateStatsSpeedSampleNulls(db); err != nil {
		t.Fatalf("migrateStatsSpeedSampleNulls() error = %v", err)
	}

	var legacy, sampled model.Channel
	if err := db.First(&legacy, 1).Error; err != nil {
		t.Fatalf("load legacy: %v", err)
	}
	if legacy.SpeedDurationSum != 0 || legacy.SpeedOutputToken != 0 {
		t.Fatalf("legacy speed sample = %d/%d, want 0/0", legacy.SpeedDurationSum, legacy.SpeedOutputToken)
	}
	if err := db.First(&sampled, 2).Error; err != nil {
		t.Fatalf("load sampled: %v", err)
	}
	if sampled.SpeedDurationSum != 3000 || sampled.SpeedOutputToken != 8888 {
		t.Fatalf("sampled speed sample = %d/%d, want preserved 3000/8888", sampled.SpeedDurationSum, sampled.SpeedOutputToken)
	}
}
