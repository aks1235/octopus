package migrate

import (
	"fmt"

	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 17,
		Up:      migrateStatsSpeedSampleReset,
	})
}

// migrateStatsSpeedSampleReset 把旧口径的速度样本清零。
//
// 速度样本最初按总耗时(含首字等待)累计, 与单条日志和上游网关的生成速度口径不一致;
// 两列必须来自同一批样本才能相除, 无法事后拆出首字等待, 故整体归零, 从新口径重新累计。
func migrateStatsSpeedSampleReset(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	tables := []interface{}{
		&model.Channel{},
		&model.ChannelKey{},
		&model.ChannelModel{},
		&model.ChannelModelRetired{},
		&model.StatsTotal{},
		&model.StatsDaily{},
		&model.StatsHourly{},
		&model.StatsChannelDaily{},
		&model.StatsModelDaily{},
		&model.StatsAPIKey{},
	}
	for _, table := range tables {
		if !db.Migrator().HasTable(table) {
			continue
		}
		updates := map[string]interface{}{}
		for _, col := range []string{"speed_duration_sum", "speed_output_token"} {
			if db.Migrator().HasColumn(table, col) {
				updates[col] = 0
			}
		}
		if len(updates) == 0 {
			continue
		}
		if err := db.Model(table).Where("1 = 1").Updates(updates).Error; err != nil {
			return fmt.Errorf("failed to reset speed samples on %T: %w", table, err)
		}
	}
	return nil
}
