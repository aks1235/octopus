package migrate

import (
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

// TestMigrateStatsLatencyNulls 验证延时统计新列的老行 NULL 被归零, 已有样本不被覆盖。
func TestMigrateStatsLatencyNulls(t *testing.T) {
	db := openMigrationTestDB(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.StatsDaily{}); err != nil {
		t.Fatalf("AutoMigrate() error = %v", err)
	}

	if err := db.Create(&model.Channel{
		ID: 1, ChannelConfig: model.ChannelConfig{Name: "legacy", BaseURL: "http://up"},
	}).Error; err != nil {
		t.Fatalf("create legacy channel: %v", err)
	}
	if err := db.Exec("UPDATE channels SET duration_sum = NULL, duration_count = NULL, ftut_sum = NULL, ftut_count = NULL WHERE id = 1").Error; err != nil {
		t.Fatalf("set legacy nulls: %v", err)
	}
	if err := db.Create(&model.Channel{
		ID: 2, ChannelConfig: model.ChannelConfig{Name: "sampled", BaseURL: "http://up"},
		StatsMetrics: model.StatsMetrics{DurationSum: 3000, DurationCount: 2, FtutSum: 500, FtutCount: 1},
	}).Error; err != nil {
		t.Fatalf("create sampled channel: %v", err)
	}

	if err := migrateStatsLatencyNulls(db); err != nil {
		t.Fatalf("migrateStatsLatencyNulls() error = %v", err)
	}

	var legacy, sampled model.Channel
	if err := db.First(&legacy, 1).Error; err != nil {
		t.Fatalf("load legacy: %v", err)
	}
	if legacy.DurationSum != 0 || legacy.DurationCount != 0 || legacy.FtutSum != 0 || legacy.FtutCount != 0 {
		t.Fatalf("legacy latency = %+v, want all zero", legacy.StatsMetrics)
	}
	if err := db.First(&sampled, 2).Error; err != nil {
		t.Fatalf("load sampled: %v", err)
	}
	if sampled.DurationSum != 3000 || sampled.DurationCount != 2 || sampled.FtutSum != 500 || sampled.FtutCount != 1 {
		t.Fatalf("sampled latency = %+v, want preserved 3000/2 500/1", sampled.StatsMetrics)
	}
}
