package model

type StatsMetrics struct {
	InputToken int64 `json:"input_token" gorm:"bigint"` // 输入词元合计, 含缓存命中与缓存写入
	// 缓存命中/写入是 InputToken 的拆分项, 不是额外增量: 新增输入 = InputToken - CacheReadToken - CacheWriteToken。
	// 上游没返回 prompt_tokens_details 时为 0, 此时全部输入都算新增输入。
	CacheReadToken  int64   `json:"cache_read_token" gorm:"bigint"`
	CacheWriteToken int64   `json:"cache_write_token" gorm:"bigint"`
	OutputToken     int64   `json:"output_token" gorm:"bigint"`
	InputCost       float64 `json:"input_cost" gorm:"type:real"`
	OutputCost      float64 `json:"output_cost" gorm:"type:real"`
	WaitTime        int64   `json:"wait_time" gorm:"bigint"` // 累计等待耗时(毫秒); 渠道维度为各轮首帧等待之和。
	// 延时统计只用成功样本: 失败/取消的耗时不能代表渠道正常响应速度, 单独由成功率体现。
	DurationSum   int64 `json:"duration_sum" gorm:"bigint"`   // 成功请求总耗时累计(毫秒), 平均耗时 = DurationSum / DurationCount。
	DurationCount int64 `json:"duration_count" gorm:"bigint"` // 成功请求总耗时样本数; 0 表示暂无样本。
	// 输出速度单独成对累计: SpeedDurationSum/SpeedOutputToken 只记成功且带输出词元的请求,
	// 与 DurationSum 解耦, 避免历史全量 OutputToken 或旧耗时样本混进速度的分子分母。
	SpeedDurationSum int64 `json:"speed_duration_sum" gorm:"bigint"` // 输出速度样本耗时累计(毫秒)。
	SpeedOutputToken int64 `json:"speed_output_token" gorm:"bigint"` // 输出速度样本输出词元累计, 速度 = SpeedOutputToken / (SpeedDurationSum / 1000)。
	FtutSum          int64 `json:"ftut_sum" gorm:"bigint"`           // 成功流式请求首字耗时累计(毫秒), 平均首字 = FtutSum / FtutCount。
	FtutCount        int64 `json:"ftut_count" gorm:"bigint"`         // 成功流式请求首字样本数; 0 表示暂无样本。
	RequestSuccess   int64 `json:"request_success" gorm:"bigint"`
	RequestFailed    int64 `json:"request_failed" gorm:"bigint"`
}

type StatsTotal struct {
	ID int `gorm:"primaryKey"`
	StatsMetrics
}

type StatsHourly struct {
	// (date, hour) 复合主键: 小时行按日期留存而非 24 格环形覆盖, 保留期内任意一天的小时曲线都可查。
	// 由迁移 013 从旧的 hour 单列主键重建而来, 老表行按行内 date 值并入。
	Date string `json:"date" gorm:"primaryKey"` // 统计日期, 格式 20060102
	Hour int    `json:"hour" gorm:"primaryKey"` // 0-23
	StatsMetrics
}

type StatsDaily struct {
	Date string `json:"date" gorm:"primaryKey"`
	StatsMetrics
}

// StatsChannelDaily 渠道按天汇总(永久账): 由 relay_logs 聚合折叠而来, 不随日志保留期清理。
// (date, channel_id) 复合主键: 同日同渠道恒一行, 折叠时整体替换即幂等;
// 名称取当日字典序最大值(与聚合口径一致), 同日改名不拆行。
type StatsChannelDaily struct {
	Date        string `json:"date" gorm:"primaryKey"`       // 统计日期, 格式 20060102
	ChannelID   int    `json:"channel_id" gorm:"primaryKey"` // 渠道 ID
	ChannelName string `json:"channel_name"`                 // 渠道名(当日 MAX)
	StatsMetrics
}

// StatsModelDaily 模型(请求模型名, 即分组名)按天汇总(永久账), 语义同 StatsChannelDaily。
type StatsModelDaily struct {
	Date      string `json:"date" gorm:"primaryKey"`       // 统计日期, 格式 20060102
	ModelName string `json:"model_name" gorm:"primaryKey"` // 请求模型名(分组名)
	StatsMetrics
}

type StatsAPIKey struct {
	APIKeyID int `json:"api_key_id" gorm:"primaryKey"`
	StatsMetrics
}

// Add aggregates another StatsMetrics into the current one.
func (s *StatsMetrics) Add(delta StatsMetrics) {
	s.InputToken += delta.InputToken
	s.CacheReadToken += delta.CacheReadToken
	s.CacheWriteToken += delta.CacheWriteToken
	s.OutputToken += delta.OutputToken
	s.InputCost += delta.InputCost
	s.OutputCost += delta.OutputCost
	s.WaitTime += delta.WaitTime
	s.DurationSum += delta.DurationSum
	s.DurationCount += delta.DurationCount
	s.SpeedDurationSum += delta.SpeedDurationSum
	s.SpeedOutputToken += delta.SpeedOutputToken
	s.FtutSum += delta.FtutSum
	s.FtutCount += delta.FtutCount
	s.RequestSuccess += delta.RequestSuccess
	s.RequestFailed += delta.RequestFailed
}
