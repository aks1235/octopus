package migrate

import (
	"fmt"

	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 15,
		Up:      migrateStatsLatencyNulls,
	})
}

// migrateStatsLatencyNulls 把延时统计新增列在旧行上的 NULL 归零。
//
// 新增列由 AutoMigrate 自动补到老表上, 老行不会走 Go 零值写入, 库内可能是 NULL;
// 读取侧虽能落到 0, 但后续 SUM/比较/导出对 NULL 更敏感, 这里统一写回 0。
// 只修 NULL, 不覆盖已有样本, 可安全重跑。
func migrateStatsLatencyNulls(db *gorm.DB) error {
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
	columns := []string{"duration_sum", "duration_count", "ftut_sum", "ftut_count"}
	for _, table := range tables {
		if !db.Migrator().HasTable(table) {
			continue
		}
		for _, col := range columns {
			if !db.Migrator().HasColumn(table, col) {
				continue
			}
			if err := db.Model(table).Where(col+" IS NULL").Update(col, 0).Error; err != nil {
				return fmt.Errorf("failed to normalize %T.%s: %w", table, col, err)
			}
		}
	}
	return nil
}
