package op

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/utils/cache"
	"github.com/charmbracelet/log"
	"github.com/dlclark/regexp2"
	"gorm.io/gorm"
)

var (
	channelCache      = cache.New[int, model.Channel](16)      // 渠道配置的进程内副本。
	channelKeyCache   = cache.New[int, model.ChannelKey](16)   // 渠道凭据的进程内副本。
	channelModelCache = cache.New[int, model.ChannelModel](16) // 渠道模型的进程内副本。
	channelGrantCache = cache.New[int, model.ChannelGrant](16) // 渠道授权的进程内副本。
)

// 已定义的全部协议位, 用于校验提交的协议掩码。
const definedProtocols = model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse | model.ProtocolAnthropicMessage | model.ProtocolTypeSafeSystemOne

// ChannelDetailGet 返回指定渠道的完整配置, 供编辑表单读取。
func ChannelDetailGet(id int) (model.ChannelDetail, error) {
	channel, ok := channelCache.Get(id)
	if !ok {
		return model.ChannelDetail{}, fmt.Errorf("channel not found")
	}
	return channelDetail(channel), nil
}

// ChannelStatsList 返回全部渠道及其模型的累计统计, 自带名称与启停状态, 同时充当列表页的渠道列表。
// 不带整份配置: 路径, 代理与凭据明文只在编辑时用得上, 由 ChannelDetailGet 按主键单独给出。
func ChannelStatsList() []model.ChannelStats {
	modelsByChannel := make(map[int][]model.ChannelModelStats, channelCache.Len())
	for _, channelModel := range channelModelCache.GetAll() {
		modelsByChannel[channelModel.ChannelID] = append(modelsByChannel[channelModel.ChannelID], model.ChannelModelStats{
			ModelID:      channelModel.ID,
			ModelName:    channelModel.Name,
			StatsMetrics: channelModel.StatsMetrics,
		})
	}
	// 已下线模型的账本另存一张表(见 model.ChannelModelRetired), 与在线模型合并在同一次响应里:
	// 渠道页要同时看到"还在用的"和"曾经用过、上游已下架的", 不必为后者再开一个接口。
	// 读库失败只退化掉归档行: 在线统计全来自缓存, 不该因账本读失败而让整个渠道列表报错。
	var retiredModels []model.ChannelModelRetired
	if conn := db.GetDB(); conn != nil {
		if err := conn.Order("retired_at DESC").Find(&retiredModels).Error; err != nil {
			log.Warnf("failed to load retired channel models: %v", err)
			retiredModels = nil
		}
	}
	retiredByChannel := make(map[int][]model.ChannelModelStats, len(retiredModels))
	for _, retired := range retiredModels {
		retiredByChannel[retired.ChannelID] = append(retiredByChannel[retired.ChannelID], model.ChannelModelStats{
			ModelID:      retired.ID,
			ModelName:    retired.Name,
			Retired:      true,
			RetiredAt:    retired.RetiredAt,
			StatsMetrics: retired.StatsMetrics,
		})
	}

	stats := make([]model.ChannelStats, 0, channelCache.Len())
	for _, channel := range channelCache.GetAll() {
		// 在线模型在前、已下线模型在后: 调用方按顺序分组展示时不必再排序。
		// 新建切片而非就地 append, 免得后续改动误改 modelsByChannel 里其他渠道看不到的共享底层数组。
		models := make([]model.ChannelModelStats, 0, len(modelsByChannel[channel.ID])+len(retiredByChannel[channel.ID]))
		models = append(models, modelsByChannel[channel.ID]...)
		models = append(models, retiredByChannel[channel.ID]...)
		// 健康状态字段取自缓存条目的副本并随新元素给出, 不就地改缓存对象:
		// GetAll 返回的元素是共享快照, 就地改写会把只读状态漏进其他读取方。
		stats = append(stats, model.ChannelStats{
			ChannelID:       channel.ID,
			ChannelName:     channel.Name,
			Enabled:         channel.Enabled,
			Official:        channel.Official,
			Models:          models,
			StatsMetrics:    channel.StatsMetrics,
			HealthFailCount: channel.HealthFailCount,
			LastHealthError: channel.LastHealthError,
			LastHealthAt:    channel.LastHealthAt,
			AutoDisabled:    channel.AutoDisabled,
		})
	}
	return stats
}

// ChannelKeyFirst 返回渠道里第一条启用的凭据, 供"每渠道只需一把 key"的旁路调用使用,
// 目前是 OpenCode Go 的套餐额度采集。
//
// 按主键取最小的一条而非缓存遍历的第一条: 缓存遍历顺序随机, 同一渠道多条凭据时会让两次采集
// 用上不同的 key; 额度是套餐级共享窗口, 不同 key 查到的结果相同, 但结果不该在两次刷新之间跳。
// 没有启用凭据时返回 false 而不是空 key —— 空 key 打到上游只会换来一个 401, 不如在这里说清楚。
func ChannelKeyFirst(channelID int) (model.ChannelKeyConfig, bool) {
	var picked model.ChannelKey
	found := false
	for _, channelKey := range channelKeyCache.GetAll() {
		if channelKey.ChannelID != channelID || !channelKey.Enabled {
			continue
		}
		if !found || channelKey.ID < picked.ID {
			picked, found = channelKey, true
		}
	}
	if !found {
		return model.ChannelKeyConfig{}, false
	}
	return picked.ChannelKeyConfig, true
}

// ChannelKeyStatsList 返回指定渠道各凭据的累计统计, 供统计页在模型维度之外按凭据维度查看。
// 与 ChannelStatsList 同一来源与新鲜度: 凭据统计由转发链路在内存累加并定时落库, 此处只读缓存副本, 不做聚合。
// 不带凭据明文: 统计页只看名称与计数, 明文只在编辑表单里用得上。
func ChannelKeyStatsList(channelID int) ([]model.ChannelKeyStats, error) {
	if _, ok := channelCache.Get(channelID); !ok {
		return nil, fmt.Errorf("channel not found")
	}
	keys := make([]model.ChannelKeyStats, 0)
	for _, channelKey := range channelKeyCache.GetAll() {
		if channelKey.ChannelID != channelID {
			continue
		}
		keys = append(keys, model.ChannelKeyStats{
			KeyID:        channelKey.ID,
			KeyName:      channelKey.Name,
			Enabled:      channelKey.Enabled,
			StatsMetrics: channelKey.StatsMetrics,
		})
	}
	// 按名称定序: 缓存遍历顺序随机, 而统计页不提供排序开关, 顺序须由此处定稿(与 channelDetail 的凭据排序一致)。
	sort.Slice(keys, func(i, j int) bool { return keys[i].KeyName < keys[j].KeyName })
	return keys, nil
}

// ChannelCreate 创建渠道及其凭据, 模型与授权, 返回创建后的完整配置。
// 三者在同一事务内落库: 授权按名称引用两侧, 待凭据与模型拿到主键后由 syncChannelGrants 解析,
// 由此建一个带授权的渠道只需一趟请求。
func ChannelCreate(detail *model.ChannelDetail, ctx context.Context) (*model.ChannelDetail, error) {
	if err := normalizeChannelDetail(detail); err != nil {
		return nil, err
	}

	channel := model.Channel{ChannelConfig: detail.ChannelConfig}
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&channel).Error; err != nil {
			return fmt.Errorf("failed to create channel: %w", err)
		}
		return syncChannelChildren(tx, channel.ID, detail)
	}); err != nil {
		return nil, err
	}

	channelCache.Set(channel.ID, channel)
	// 凭据, 模型与授权的主键都在事务内分配, 此刻只在库里; 重载子表缓存以让授权候选与转发都能查到。
	if err := reloadChannelChildren(ctx, channel.ID); err != nil {
		return nil, err
	}
	// 新渠道的模型可能命中分组成员正则, 重算正则分组以即时吸纳。
	if err := GroupRegexSync(ctx); err != nil {
		return nil, fmt.Errorf("failed to sync regex groups: %w", err)
	}
	// 新渠道的模型名也可能包含手动分组名, 按编辑器「自动添加」的同口径吸纳为手动分组成员(只增不减)。
	if err := GroupManualAbsorb(ctx, channel.ID); err != nil {
		return nil, fmt.Errorf("failed to absorb manual group members: %w", err)
	}
	created := channelDetail(channel)
	return &created, nil
}

// ChannelUpdate 按提交的完整配置整体替换渠道及其凭据, 模型与授权, 返回刷新后的配置。
// 提交即全量而非按字段比对增量: 渠道是人工编辑的十几个字段, 表单本就一次给出完整配置,
// 未列出的凭据与模型会被删除并级联删除其授权。
func ChannelUpdate(detail *model.ChannelDetail, ctx context.Context) (*model.ChannelDetail, error) {
	cached, ok := channelCache.Get(detail.ID)
	if !ok {
		return nil, fmt.Errorf("channel not found")
	}
	if err := normalizeChannelDetail(detail); err != nil {
		return nil, err
	}
	// 云账号 SK 读取接口不回传, 编辑表单提交的空串表示"沿用原值"。
	// 但换了 AK 就必须重填 SK: 否则会把新账号配上旧密钥, 采集一律鉴权失败且难以看出原因。
	if detail.PlanQuotaSecretAccessKey == "" &&
		cached.PlanQuotaSecretAccessKey != "" &&
		detail.PlanQuotaAccessKeyID == cached.PlanQuotaAccessKeyID {
		detail.PlanQuotaSecretAccessKey = cached.PlanQuotaSecretAccessKey
	}
	// 勾选跳过健康检查即接管被自动禁用的渠道: 随保存恢复启用并清空健康状态, 被误禁用的渠道无需等下一轮探测。
	restoreOnSkip := detail.HealthCheckSkip && cached.AutoDisabled

	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 逐列点名而不整行覆盖: 全量提交下 enabled 置假与被清空的可选字段都必须落库, 按零值跳过会写不进去;
		// 而统计列由转发累加, 不在提交范围内, 整行覆盖会把它抹回提交时的旧值。
		// 人工提交启用即接管渠道, 随提交一并清掉自动禁用标记; 提交禁用则保留标记, 让自动禁用的渠道继续探测以便恢复。
		columns := []string{"name", "dialect", "enabled", "base_url",
			"openai_base_url", "anthropic_base_url",
			"openai_chat_completion_path", "openai_response_path", "anthropic_message_path",
			"proxy", "channel_proxy", "custom_header", "param_override", "match_regex",
			"health_check_skip", "official",
			"plan_quota_vendor", "plan_quota_kind", "plan_quota_access_key_id", "plan_quota_secret_access_key"}
		if detail.Enabled {
			columns = append(columns, "auto_disabled")
		}
		if err := tx.Model(&model.Channel{}).Where("id = ?", detail.ID).
			Select(columns).
			Updates(&model.Channel{ChannelConfig: detail.ChannelConfig}).Error; err != nil {
			return fmt.Errorf("failed to update channel: %w", err)
		}
		// 恢复写在主更新之后: 表单对被自动禁用的渠道读出的是禁用态, 提交的 enabled 为假, 以接管语义为准强制恢复。
		if restoreOnSkip {
			if err := tx.Model(&model.Channel{}).Where("id = ?", detail.ID).
				Updates(map[string]any{"enabled": true, "auto_disabled": false, "health_fail_count": 0}).Error; err != nil {
				return fmt.Errorf("failed to restore auto-disabled channel: %w", err)
			}
		}
		return syncChannelChildren(tx, detail.ID, detail)
	}); err != nil {
		return nil, err
	}

	// 缓存条目由提交的配置重建, 统计与健康状态从原条目搬过来: 统计含本轮尚未落库的累加,
	// 健康状态由健康检查任务维护且不在提交范围内, 两者都比库内的行或提交的表单更新。
	channelStatsNeedUpdateLock.Lock()
	channel := model.Channel{ID: detail.ID, ChannelConfig: detail.ChannelConfig}
	if cached, ok := channelCache.Get(detail.ID); ok {
		channel.StatsMetrics = cached.StatsMetrics
		channel.HealthFailCount = cached.HealthFailCount
		channel.LastHealthError = cached.LastHealthError
		channel.LastHealthAt = cached.LastHealthAt
		channel.AutoDisabled = cached.AutoDisabled
	}
	if detail.Enabled {
		channel.AutoDisabled = false
	}
	// 与库内的恢复写法保持一致: 勾选跳过后渠道不再被探测, 遗留的失败计数已无意义, 一并清零。
	if restoreOnSkip {
		channel.Enabled = true
		channel.AutoDisabled = false
		channel.HealthFailCount = 0
	}
	channelCache.Set(detail.ID, channel)
	channelStatsNeedUpdateLock.Unlock()

	// 凭据, 模型与授权的增删都会改变可选路由集合, 重载该渠道的三类缓存并刷新分组。
	if err := reloadChannelChildren(ctx, detail.ID); err != nil {
		return nil, err
	}
	if err := groupRefreshCache(ctx); err != nil {
		return nil, fmt.Errorf("failed to refresh groups: %w", err)
	}
	// 模型与授权的增删会改变正则分组的命中集合, 重算以即时吸纳与移除。
	if err := GroupRegexSync(ctx); err != nil {
		return nil, fmt.Errorf("failed to sync regex groups: %w", err)
	}
	// 模型与授权的增删同样改变手动分组的命中集合, 按同口径吸纳新成员; 吸纳只增不减, 既有成员不动。
	if err := GroupManualAbsorb(ctx, detail.ID); err != nil {
		return nil, fmt.Errorf("failed to absorb manual group members: %w", err)
	}
	updated := channelDetail(channel)
	return &updated, nil
}

// normalizeChannelConfig 补齐提交配置中的默认值并校验协议路径。
// 路径留空会与地址拼成错误的上游地址, 故一律回退到协议默认路径; Header 恒为数组, 免得落库后读出 null。
// 全部字段在此去空白: 落库后的配置被读侧无条件信任, 空白与空串都不会再传到转发链路。
func normalizeChannelConfig(config model.ChannelConfig) (model.ChannelConfig, error) {
	config.Name = strings.TrimSpace(config.Name)
	if config.Name == "" {
		return config, fmt.Errorf("channel name is required")
	}
	config.BaseURL = strings.TrimSpace(config.BaseURL)
	config.OpenAIBaseURL = strings.TrimSpace(config.OpenAIBaseURL)
	config.AnthropicBaseURL = strings.TrimSpace(config.AnthropicBaseURL)
	if config.BaseURL == "" {
		return config, fmt.Errorf("channel base url is required")
	}
	if config.Dialect == "" {
		config.Dialect = model.DialectGeneric
	}
	var err error
	if config.OpenAIChatCompletionPath, err = normalizedPath(config.OpenAIChatCompletionPath, "/v1/chat/completions"); err != nil {
		return config, err
	}
	if config.OpenAIResponsePath, err = normalizedPath(config.OpenAIResponsePath, "/v1/responses"); err != nil {
		return config, err
	}
	if config.AnthropicMessagePath, err = normalizedPath(config.AnthropicMessagePath, "/v1/messages"); err != nil {
		return config, err
	}
	// System One 路径留空即沿用库默认(/systemone), 故此处不填默认值; 填了按前导斜杠校验。
	if config.TypeSafeSystemOnePath, err = normalizedPath(config.TypeSafeSystemOnePath, ""); err != nil {
		return config, err
	}
	if config.CustomHeader == nil {
		config.CustomHeader = []model.CustomHeader{}
	}

	config.ChannelProxy = strings.TrimSpace(config.ChannelProxy)
	config.ParamOverride = strings.TrimSpace(config.ParamOverride)
	config.MatchRegex = strings.TrimSpace(config.MatchRegex)
	return config, nil
}

// normalizeChannelDetail 规范化整份提交配置; 渠道自身的字段交由 normalizeChannelConfig 处理。
// 凭据, 模型与授权的名称在此去空白并校验非空: 名称是三者的匹配与引用依据, 集中在入口清理后,
// 下游三个同步函数拿到的即是干净数据, 无需各自再 trim 一遍。
func normalizeChannelDetail(detail *model.ChannelDetail) error {
	config, err := normalizeChannelConfig(detail.ChannelConfig)
	if err != nil {
		return err
	}
	detail.ChannelConfig = config

	for i := range detail.Keys {
		detail.Keys[i].Name = strings.TrimSpace(detail.Keys[i].Name)
		if detail.Keys[i].Name == "" {
			return fmt.Errorf("channel key name is required")
		}
		// 凭据两端的空白会被原样拼进认证 Header, 一并去掉。
		detail.Keys[i].Key = strings.TrimSpace(detail.Keys[i].Key)
	}
	for i := range detail.Models {
		detail.Models[i] = strings.TrimSpace(detail.Models[i])
		if detail.Models[i] == "" {
			return fmt.Errorf("channel model name is required")
		}
	}
	for i := range detail.Grants {
		detail.Grants[i].ModelName = strings.TrimSpace(detail.Grants[i].ModelName)
		detail.Grants[i].KeyName = strings.TrimSpace(detail.Grants[i].KeyName)
	}
	return nil
}

// syncChannelChildren 按提交的完整配置整体替换渠道下的凭据, 模型与授权。
// 凭据与模型必须先落库: 授权引用两者的主键, 新增的两者在同一事务内才拿得到。
func syncChannelChildren(tx *gorm.DB, channelID int, detail *model.ChannelDetail) error {
	if err := syncChannelKeys(tx, channelID, detail.Keys); err != nil {
		return err
	}
	if err := syncChannelModels(tx, channelID, detail.Models); err != nil {
		return err
	}
	return syncChannelGrants(tx, channelID, detail.Grants)
}

// ChannelEnabled 更新渠道启用状态。
// 人工重新启用即接管渠道: 一并清掉自动禁用标记, 此后健康检查不再对它自动启停;
// 人工禁用不动失败计数, 计数由之后的探测自行归零。
func ChannelEnabled(id int, enabled bool, ctx context.Context) error {
	channel, ok := channelCache.Get(id)
	if !ok {
		return fmt.Errorf("channel not found")
	}
	updates := map[string]any{"enabled": enabled}
	if enabled {
		updates["auto_disabled"] = false
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return err
	}
	channel.Enabled = enabled
	if enabled {
		channel.AutoDisabled = false
	}
	channelCache.Set(id, channel)
	// 启停不改模型集合, 正则命中不会变化, 重算只是按约定兜底, 保持分组与渠道状态一致。
	if err := GroupRegexSync(ctx); err != nil {
		return fmt.Errorf("failed to sync regex groups: %w", err)
	}
	return nil
}

// ChannelHealthFail 落库一次健康检查失败: 记录递增后的连续失败次数, 失败原因与完成时间。
// disable 由调用方按阈值判定给出: 为真时渠道被置为禁用并打上自动禁用标记, 供列表页展示与后续自动解禁。
// 与 ChannelUpdate 的用户编辑语义分离: 只动健康状态与启停两列, 不触碰其余配置与统计。
func ChannelHealthFail(id int, failCount int, reason string, checkedAt int64, disable bool, ctx context.Context) error {
	if _, ok := channelCache.Get(id); !ok {
		return fmt.Errorf("channel not found")
	}
	updates := map[string]any{
		"health_fail_count": failCount,
		"last_health_error": reason,
		"last_health_at":    checkedAt,
	}
	if disable {
		updates["enabled"] = false
		updates["auto_disabled"] = true
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return fmt.Errorf("failed to update channel health: %w", err)
	}
	// 改库成功后再改缓存副本, 顺序与 ChannelEnabled 一致; 持有统计待写锁再改写,
	// 与统计累加互斥, 免得改写丢掉本轮尚未落库的累加。
	channelStatsNeedUpdateLock.Lock()
	defer channelStatsNeedUpdateLock.Unlock()
	channel, ok := channelCache.Get(id)
	if !ok {
		// 渠道在探测与落库之间被并发删除, 缓存已无此条目, 无从改写。
		return nil
	}
	channel.HealthFailCount = failCount
	channel.LastHealthError = reason
	channel.LastHealthAt = checkedAt
	if disable {
		channel.Enabled = false
		channel.AutoDisabled = true
	}
	channelCache.Set(id, channel)
	return nil
}

// ChannelHealthSuccess 落库一次健康检查成功: 清零连续失败次数与失败原因。
// reenable 由调用方按"自动禁用且未启用"判定后给出: 为真时恢复启用并清掉自动禁用标记;
// 人工禁用的渠道本就不会成为探测候选, 由此不会经此被翻回启用。
func ChannelHealthSuccess(id int, checkedAt int64, reenable bool, ctx context.Context) error {
	if _, ok := channelCache.Get(id); !ok {
		return fmt.Errorf("channel not found")
	}
	updates := map[string]any{
		"health_fail_count": 0,
		"last_health_error": "",
		"last_health_at":    checkedAt,
	}
	if reenable {
		updates["enabled"] = true
		updates["auto_disabled"] = false
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return fmt.Errorf("failed to update channel health: %w", err)
	}
	channelStatsNeedUpdateLock.Lock()
	defer channelStatsNeedUpdateLock.Unlock()
	channel, ok := channelCache.Get(id)
	if !ok {
		// 渠道在探测与落库之间被并发删除, 缓存已无此条目, 无从改写。
		return nil
	}
	channel.HealthFailCount = 0
	channel.LastHealthError = ""
	channel.LastHealthAt = checkedAt
	if reenable {
		channel.Enabled = true
		channel.AutoDisabled = false
	}
	channelCache.Set(id, channel)
	return nil
}

// ChannelModelReconcile 按探测结果对单个凭据名下的模型与授权对账(替换语义)。
// 供健康检查把每轮探测拉到的上游模型清单落库: 上游已下线的模型不再保留, 新模型带协议位加入,
// 与编辑器手动探测(43d6cae)同一款语义 —— 本轮结果替换该凭据名下的授权, 其他凭据的授权原样保留;
// 模型集合按授权表实际存在重导出, 无授权的孤立模型随之删除, 分组成员的级联消失属预期。
// 事务内按「其他凭据现状 + 本凭据过滤后的探测结果」重建渠道的模型与授权, 复用保存路径的
// syncChannelModels 与 syncChannelGrants, 由此保留行的主键与统计、级联清理路径与人工保存完全同口径。
// 无实际变更时短路返回, 不触发缓存重载与分组重算, 避免每个健康检查周期空转。
// 空清单由调用方按护栏拦截, 此处再兜一道防御直接拒绝。
func ChannelModelReconcile(ctx context.Context, channelID int, keyName string, fetched []model.ChannelFetchModel) error {
	if len(fetched) == 0 {
		return fmt.Errorf("reconcile of channel %d key %q got empty model list", channelID, keyName)
	}
	return modelReconcile(ctx, channelID, keyName, fetched, true)
}

// ChannelModelClear 清空单个凭据名下的模型与授权。
//
// 供"连续多轮拉不到模型清单"的渠道收尾: 上游 200 但空列表, 或两侧都报错, 都说明这个凭据已经
// 拿不到任何模型(账户失效、分组被撤销、权限被收回)。清单留着只会继续向不存在的模型发请求,
// 并占据分组成员的位置。"本身没有模型列表接口"的渠道由 health_check_skip 排除, 不会走到这里。
//
// 与 ChannelModelReconcile 共用同一套事务与收尾, 区别只在于不受"空清单不对账"那道护栏约束
// —— 护栏保护的正是本函数要清掉的残骸。其他凭据名下的模型与授权原样保留。
func ChannelModelClear(ctx context.Context, channelID int, keyName string) error {
	return modelReconcile(ctx, channelID, keyName, nil, false)
}

// modelReconcile 是单凭据对账的实现; applyFilter 为真时先按渠道与全局过滤表达式收缩清单。
func modelReconcile(ctx context.Context, channelID int, keyName string, fetched []model.ChannelFetchModel, applyFilter bool) error {
	keyName = strings.TrimSpace(keyName)
	if keyName == "" {
		return fmt.Errorf("reconcile of channel %d got empty key name", channelID)
	}
	channel, ok := channelCache.Get(channelID)
	if !ok {
		return fmt.Errorf("channel not found")
	}
	kept := fetched
	if applyFilter {
		var err error
		kept, err = filterFetchedModels(channel.MatchRegex, fetched)
		if err != nil {
			return err
		}
	}

	changed := false
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// grantRef 是授权在渠道内的业务键: (模型名, 凭据名) 组合唯一, 对账的匹配与比对都按它寻址。
		type grantRef struct {
			modelName string
			keyName   string
		}
		var channelKeys []model.ChannelKey
		if err := tx.Where("channel_id = ?", channelID).Find(&channelKeys).Error; err != nil {
			return fmt.Errorf("failed to load channel keys: %w", err)
		}
		keyNameByID := make(map[int]string, len(channelKeys))
		keyID := 0
		for _, channelKey := range channelKeys {
			keyNameByID[channelKey.ID] = channelKey.Name
			if channelKey.Name == keyName {
				keyID = channelKey.ID
			}
		}
		if keyID == 0 {
			// 探测与落库之间凭据被并发删除: 不确定就不动, 留给下一轮按新状态重算。
			return fmt.Errorf("channel key %q not found in channel %d", keyName, channelID)
		}
		var channelModels []model.ChannelModel
		if err := tx.Where("channel_id = ?", channelID).Find(&channelModels).Error; err != nil {
			return fmt.Errorf("failed to load channel models: %w", err)
		}
		modelNameByID := make(map[int]string, len(channelModels))
		modelIDs := make([]int, 0, len(channelModels))
		existingModelNames := make(map[string]struct{}, len(channelModels))
		for _, channelModel := range channelModels {
			modelNameByID[channelModel.ID] = channelModel.Name
			modelIDs = append(modelIDs, channelModel.ID)
			existingModelNames[channelModel.Name] = struct{}{}
		}
		var grants []model.ChannelGrant
		if len(modelIDs) > 0 {
			if err := tx.Where("channel_model_id IN ?", modelIDs).Find(&grants).Error; err != nil {
				return fmt.Errorf("failed to load channel grants: %w", err)
			}
		}

		// 现有授权按业务键索引; 引用的模型或凭据已不在本渠道(异常数据)时跳过,
		// 让它落入"不在目标集合"而被本轮回收到与保存路径一致的干净状态。
		existing := make(map[grantRef]model.Protocol, len(grants))
		for _, grant := range grants {
			grantModelName, modelOK := modelNameByID[grant.ChannelModelID]
			grantKeyName, keyOK := keyNameByID[grant.ChannelKeyID]
			if !modelOK || !keyOK {
				continue
			}
			existing[grantRef{grantModelName, grantKeyName}] = grant.Protocols
		}

		// 目标集合 = 其他凭据现状 + 本凭据过滤后的探测结果; 探测清单内重名条目的协议位取并集,
		// 免得同凭据同模型的重复项把唯一索引撞出事务失败。
		desired := make(map[grantRef]model.Protocol, len(existing)+len(kept))
		for ref, protocols := range existing {
			if ref.keyName != keyName {
				desired[ref] = protocols
			}
		}
		for _, item := range kept {
			ref := grantRef{item.Name, keyName}
			protocols := item.Protocols
			// 含 System One 位的授权视为人工维护: 决策端点不会出现在 /models 清单里, 探测结果推不出该位,
			// 重算既会把它冲掉, 又会把只走决策的模型误标成对话协议(chat 请求随后会来撞它并推进冷却)。
			// 故这一对的协议位原样保留, 只跟随模型存在性对账。
			if old, ok := existing[ref]; ok && old&model.ProtocolTypeSafeSystemOne != 0 {
				protocols = old
			}
			desired[ref] |= protocols
		}
		// 模型集合按目标授权表重导出: 无授权的孤立模型不再保留。
		desiredModelNames := make(map[string]struct{}, len(desired))
		for ref := range desired {
			desiredModelNames[ref.modelName] = struct{}{}
		}
		if maps.Equal(existing, desired) && maps.Equal(existingModelNames, desiredModelNames) {
			return nil
		}
		changed = true

		// 请求集合按名称定序后交给保存路径的同步函数: 顺序稳定, 行为与人工提交完全一致。
		requestedModels := make([]string, 0, len(desiredModelNames))
		for name := range desiredModelNames {
			requestedModels = append(requestedModels, name)
		}
		sort.Strings(requestedModels)
		requestedGrants := make([]model.ChannelGrantConfig, 0, len(desired))
		for ref, protocols := range desired {
			requestedGrants = append(requestedGrants, model.ChannelGrantConfig{
				ModelName: ref.modelName, KeyName: ref.keyName, Protocols: protocols})
		}
		sort.Slice(requestedGrants, func(i, j int) bool {
			if requestedGrants[i].ModelName != requestedGrants[j].ModelName {
				return requestedGrants[i].ModelName < requestedGrants[j].ModelName
			}
			return requestedGrants[i].KeyName < requestedGrants[j].KeyName
		})
		if err := syncChannelModels(tx, channelID, requestedModels); err != nil {
			return err
		}
		return syncChannelGrants(tx, channelID, requestedGrants)
	}); err != nil {
		return err
	}
	if !changed {
		return nil
	}

	// 收尾与 ChannelUpdate 同款: 凭据, 模型与授权的增删改变可选路由集合, 重载缓存并刷新分组;
	// 正则分组重算即时吸纳与移除, 手动分组按同口径吸纳新成员, 前端经既有分组读取路径看到变化。
	if err := reloadChannelChildren(ctx, channelID); err != nil {
		return err
	}
	if err := groupRefreshCache(ctx); err != nil {
		return fmt.Errorf("failed to refresh groups: %w", err)
	}
	if err := GroupRegexSync(ctx); err != nil {
		return fmt.Errorf("failed to sync regex groups: %w", err)
	}
	if err := GroupManualAbsorb(ctx, channelID); err != nil {
		return fmt.Errorf("failed to absorb manual group members: %w", err)
	}
	return nil
}

// ChannelFetchModels 把一次探测的两侧模型名折成渠道模型清单, 是协议位推导的唯一判定口径。
// 协议位只由"上游哪一侧端点列出了这个模型"决定: OpenAI 侧标记 Chat Completions 与 Responses,
// Anthropic 侧标记 Messages; 同名模型两侧都出现时按位或取并集。/models 无法证明任一侧生成端点
// 的实际可用性, 故 OpenAI 侧两个位都标, 由用户在界面上按需取消——勿"顺手"只标其中一个。
// 顺序保持首次出现(先 OpenAI 再 Anthropic), 界面上的模型排列才与上游返回一致, 且不随 map 遍历变化。
//
// 手动拉取(handlers.fetchModel)与自动对账(task.keyFetchModels)共用本函数。两处口径一旦分叉,
// 后果不对称: 对账是整体替换语义(ChannelModelReconcile), 自动轮次会把手动拉取勾出的协议位冲掉
// ——2026-10-16 实际踩过此坑(自动侧漏标 Chat, 生产 860 条授权只剩 Response+Message)。
// 协议位推导只改这里, 勿在调用方各写一份。
func ChannelFetchModels(openaiNames, anthropicNames []string) []model.ChannelFetchModel {
	protocolsByName := make(map[string]model.Protocol, len(openaiNames)+len(anthropicNames))
	order := make([]string, 0, len(openaiNames)+len(anthropicNames))
	fold := func(names []string, bits model.Protocol) {
		for _, name := range names {
			if _, ok := protocolsByName[name]; !ok {
				order = append(order, name)
			}
			protocolsByName[name] |= bits
		}
	}
	fold(openaiNames, model.ProtocolOpenAIChatCompletion|model.ProtocolOpenAIResponse)
	fold(anthropicNames, model.ProtocolAnthropicMessage)

	models := make([]model.ChannelFetchModel, 0, len(order))
	for _, name := range order {
		models = append(models, model.ChannelFetchModel{Name: name, Protocols: protocolsByName[name]})
	}
	return models
}

// ChannelModelsPruneByFilter 按全局过滤表达式删除全库中命中的渠道模型, 返回删除数量。
//
// 过滤表达式只在"拉取"与"对账"时收缩清单, 管不到此前已经入库的模型; 而上游常常已经拉不到清单
// (见 ChannelModelClear), 对账便永远不会删到它们。本函数供人工一次性清理这类存量。
// 删除走与对账相同的路径: 模型删除级联授权, 分组引用随授权级联消失。
func ChannelModelsPruneByFilter(ctx context.Context) (int, error) {
	globalFilter, err := SettingGetString(model.SettingKeyModelFilter)
	if err != nil {
		return 0, fmt.Errorf("failed to read global model filter: %w", err)
	}
	globalFilter = strings.TrimSpace(globalFilter)
	if globalFilter == "" {
		return 0, fmt.Errorf("global model filter is empty")
	}
	reGlobal, err := regexp2.Compile(globalFilter, regexp2.ECMAScript)
	if err != nil {
		return 0, fmt.Errorf("failed to compile global model filter: %w", err)
	}

	var channelModels []model.ChannelModel
	if err := db.GetDB().WithContext(ctx).Find(&channelModels).Error; err != nil {
		return 0, fmt.Errorf("failed to load channel models: %w", err)
	}
	hitIDs := make([]int, 0, len(channelModels))
	hits := make([]model.ChannelModel, 0, len(channelModels))
	touchedChannels := make(map[int]struct{})
	for _, channelModel := range channelModels {
		keep, err := ModelNameKept(nil, reGlobal, channelModel.Name)
		if err != nil {
			return 0, fmt.Errorf("failed to match model name %q: %w", channelModel.Name, err)
		}
		if keep {
			continue
		}
		hitIDs = append(hitIDs, channelModel.ID)
		hits = append(hits, channelModel)
		touchedChannels[channelModel.ChannelID] = struct{}{}
	}
	if len(hitIDs) == 0 {
		return 0, nil
	}

	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 与对账删除同口径: 人工清理存量也把账并进归档, 否则"清理无用模型"会顺带抹掉历史累计。
		if err := archiveRetiredModels(tx, hits, time.Now().Unix()); err != nil {
			return err
		}
		if err := clearActiveItems(tx, grantsOf(tx, "channel_model_id", hitIDs)); err != nil {
			return err
		}
		if err := tx.Delete(&model.ChannelModel{}, hitIDs).Error; err != nil {
			return fmt.Errorf("failed to delete channel models: %w", err)
		}
		return nil
	}); err != nil {
		return 0, err
	}

	// 收尾与对账同款: 删除改变可选路由集合, 逐渠道重载子表并刷新分组。
	for channelID := range touchedChannels {
		if err := reloadChannelChildren(ctx, channelID); err != nil {
			return 0, err
		}
	}
	if err := groupRefreshCache(ctx); err != nil {
		return 0, fmt.Errorf("failed to refresh groups: %w", err)
	}
	if err := GroupRegexSync(ctx); err != nil {
		return 0, fmt.Errorf("failed to sync regex groups: %w", err)
	}
	for channelID := range touchedChannels {
		if err := GroupManualAbsorb(ctx, channelID); err != nil {
			return 0, fmt.Errorf("failed to absorb manual group members: %w", err)
		}
	}
	return len(hitIDs), nil
}

// filterFetchedModels 按两层过滤正则收缩对账清单, 口径与手动探测的后端拉取完全一致:
// 渠道级白名单命中保留, 全局黑名单命中排除。正则编译失败按错误返回, 调用方跳过本轮对账;
// 全局过滤设置读取失败按不过滤处理, 与拉取路径的容错一致。
func filterFetchedModels(channelRegex string, fetched []model.ChannelFetchModel) ([]model.ChannelFetchModel, error) {
	var reChannel, reGlobal *regexp2.Regexp
	var err error
	if channelRegex = strings.TrimSpace(channelRegex); channelRegex != "" {
		if reChannel, err = regexp2.Compile(channelRegex, regexp2.ECMAScript); err != nil {
			return nil, fmt.Errorf("failed to compile channel match regex: %w", err)
		}
	}
	// 全局过滤由设置页维护, 读取失败按不过滤处理: 启动初始化会补齐默认行, 缺行只可能出现在旧库尚未刷新的瞬间。
	globalFilter, _ := SettingGetString(model.SettingKeyModelFilter)
	if globalFilter = strings.TrimSpace(globalFilter); globalFilter != "" {
		if reGlobal, err = regexp2.Compile(globalFilter, regexp2.ECMAScript); err != nil {
			return nil, fmt.Errorf("failed to compile global model filter: %w", err)
		}
	}
	if reChannel == nil && reGlobal == nil {
		return fetched, nil
	}
	kept := make([]model.ChannelFetchModel, 0, len(fetched))
	for _, item := range fetched {
		keep, err := ModelNameKept(reChannel, reGlobal, item.Name)
		if err != nil {
			return nil, fmt.Errorf("failed to match model name %q: %w", item.Name, err)
		}
		if keep {
			kept = append(kept, item)
		}
	}
	return kept, nil
}

// ModelNameKept 判定模型名在拉取列表里是否保留, 是两层过滤正则的唯一判定口径。
// 两层命中语义有意相反, 勿顺手统一:
//   - 渠道级 reChannel(re)是白名单: 配置后命中才保留, 常见用途"该渠道只要这几个模型";
//   - 全局 reGlobal 是黑名单: 命中即排除, 常见用途拦 embedding/rerank/搜索类垃圾模型。
//
// 两侧都配置时取 AND: 模型须「通过渠道白名单 且 未被全局黑名单命中」; 任一侧为 nil 不生效。
func ModelNameKept(reChannel, reGlobal *regexp2.Regexp, name string) (bool, error) {
	if reChannel != nil {
		matched, err := reChannel.MatchString(name)
		if err != nil {
			return false, err
		}
		if !matched {
			return false, nil
		}
	}
	if reGlobal != nil {
		matched, err := reGlobal.MatchString(name)
		if err != nil {
			return false, err
		}
		if matched {
			return false, nil
		}
	}
	return true, nil
}

// ChannelHealthCandidates 返回健康检查的候选渠道及其探测所需数据。
// 候选为启用中或已被自动禁用的渠道, 附带各渠道的启用凭据: 前者探测失败时递增计数,
// 后者继续探测以便恢复后自动解禁; 人工禁用的渠道不在其列, 由此不会被误翻。
// 勾选跳过健康检查的渠道不在其列: 不探测, 不计数, 也不参与自动禁用与解禁。
func ChannelHealthCandidates() []model.ChannelHealthCandidate {
	keysByChannel := make(map[int][]model.ChannelKeyConfig, channelKeyCache.Len())
	for _, channelKey := range channelKeyCache.GetAll() {
		if !channelKey.Enabled {
			continue
		}
		keysByChannel[channelKey.ChannelID] = append(keysByChannel[channelKey.ChannelID], channelKey.ChannelKeyConfig)
	}
	candidates := make([]model.ChannelHealthCandidate, 0, channelCache.Len())
	for _, channel := range channelCache.GetAll() {
		if channel.HealthCheckSkip {
			continue
		}
		if !channel.Enabled && !channel.AutoDisabled {
			continue
		}
		keys := keysByChannel[channel.ID]
		if keys == nil {
			keys = []model.ChannelKeyConfig{}
		}
		candidates = append(candidates, model.ChannelHealthCandidate{
			ID:              channel.ID,
			ChannelConfig:   channel.ChannelConfig,
			Keys:            keys,
			HealthFailCount: channel.HealthFailCount,
			AutoDisabled:    channel.AutoDisabled,
		})
	}
	return candidates
}

// ChannelDel 删除渠道及其凭据, 模型与渠道授权, 关联分组项由数据库外键级联删除。
func ChannelDel(id int, ctx context.Context) error {
	if _, ok := channelCache.Get(id); !ok {
		return fmt.Errorf("channel not found")
	}
	grantIDs := channelGrantIDs(id)
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if len(grantIDs) > 0 {
			if err := clearActiveItems(tx, grantIDs); err != nil {
				return err
			}
		}
		if err := tx.Delete(&model.Channel{}, id).Error; err != nil {
			return fmt.Errorf("failed to delete channel: %w", err)
		}
		// 归档是渠道维度的账, 渠道不存在后无归属, 随渠道一并清理。
		// 表上不设外键: 账本行数可能远多于配置行, 不让它参与配置表的级联删除。
		if err := tx.Where("channel_id = ?", id).Delete(&model.ChannelModelRetired{}).Error; err != nil {
			return fmt.Errorf("failed to delete retired channel model archives: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}

	channelStatsNeedUpdateLock.Lock()
	channelCache.Del(id)
	delete(channelStatsNeedUpdate, id)
	channelStatsNeedUpdateLock.Unlock()

	channelKeyStatsNeedUpdateLock.Lock()
	for _, channelKey := range channelKeyCache.GetAll() {
		if channelKey.ChannelID == id {
			channelKeyCache.Del(channelKey.ID)
			delete(channelKeyStatsNeedUpdate, channelKey.ID)
		}
	}
	channelKeyStatsNeedUpdateLock.Unlock()

	channelModelStatsNeedUpdateLock.Lock()
	for _, channelModel := range channelModelCache.GetAll() {
		if channelModel.ChannelID == id {
			channelModelCache.Del(channelModel.ID)
			delete(channelModelStatsNeedUpdate, channelModel.ID)
		}
	}
	channelModelStatsNeedUpdateLock.Unlock()

	channelGrantCache.Del(grantIDs...)
	if err := groupRefreshCache(ctx); err != nil {
		return fmt.Errorf("failed to refresh groups: %w", err)
	}
	// 成员行已由外键级联删除, 重算正则分组只兜意外漏删, 目标集合本就不含已删渠道的授权。
	if err := GroupRegexSync(ctx); err != nil {
		return fmt.Errorf("failed to sync regex groups: %w", err)
	}
	return nil
}

// ChannelPlanQuotaTargets 返回配置了套餐额度采集且启用中的渠道, 供定时任务逐个采集。
// 遍历缓存而非查库: 缓存条目就是当前生效的配置, 刚改完 AK/SK 的渠道不必等重启才被采到。
// 禁用的渠道不采(2026-12-29): 禁用即"这个渠道暂且不管了", 到期/失效的账号继续采只会每轮落一条
// 失败记录; 重新启用后下一轮(最长 15 分钟)自动恢复采集, 存量快照留在库里供渠道详情查看。
func ChannelPlanQuotaTargets() []model.Channel {
	targets := make([]model.Channel, 0, channelCache.Len())
	for _, channel := range channelCache.GetAll() {
		if channel.PlanQuotaVendor == "" || !channel.Enabled {
			continue
		}
		targets = append(targets, channel)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].ID < targets[j].ID })
	return targets
}

// ChannelGet 返回指定渠道的缓存副本, 供转发按地址, 路径与代理构造上游请求。
// 不补齐凭据, 模型与授权: 转发所需的授权由 ChannelGrantGet 按主键单独取, 那里已连带给出两侧。
func ChannelGet(id int) (model.Channel, error) {
	channel, ok := channelCache.Get(id)
	if !ok {
		return model.Channel{}, fmt.Errorf("channel not found")
	}
	return channel, nil
}

// ChannelGrantGet 返回可用于转发的渠道授权, 并补齐其模型与凭据。
// 渠道或凭据被停用, 以及渠道, 模型, 凭据缺失时一律返回错误, 使调用方拿到的授权必然可直接转发, 无需再逐项检查。
// 选路层以此口径过滤分组成员: 禁用渠道的成员不再被选中转发, 但仍留在分组里(禁用不等于删除)。
// 授权本身没有停用状态: 不再授权就删掉该组合, 无需保留一行停用记录。
func ChannelGrantGet(id int) (model.ChannelGrant, error) {
	grant, ok := channelGrantCache.Get(id)
	if !ok {
		return model.ChannelGrant{}, fmt.Errorf("channel grant not found")
	}
	channelModel, ok := channelModelCache.Get(grant.ChannelModelID)
	if !ok {
		return model.ChannelGrant{}, fmt.Errorf("channel model %d not found", grant.ChannelModelID)
	}
	channelKey, ok := channelKeyCache.Get(grant.ChannelKeyID)
	if !ok {
		return model.ChannelGrant{}, fmt.Errorf("channel key %d not found", grant.ChannelKeyID)
	}
	channel, ok := channelCache.Get(channelModel.ChannelID)
	if !ok {
		return model.ChannelGrant{}, fmt.Errorf("channel %d not found", channelModel.ChannelID)
	}
	if !channel.Enabled {
		return model.ChannelGrant{}, fmt.Errorf("channel %d is disabled", channel.ID)
	}
	if !channelKey.Enabled {
		return model.ChannelGrant{}, fmt.Errorf("channel key %d is disabled", channelKey.ID)
	}
	grant.ChannelModel = &channelModel
	grant.ChannelKey = &channelKey
	return grant, nil
}

// ChannelGrantCandidates 返回全部渠道授权及其展示字段, 供分组页选取成员。
// 可用性与 GroupList 补齐成员时同一口径: 渠道与凭据均启用即可用, 由此候选与已选成员不会各判一套。
// 两侧任一缺失的授权直接跳过: 它无法转发, 也无从展示名称。
func ChannelGrantCandidates() []model.ChannelGrantCandidate {
	candidates := make([]model.ChannelGrantCandidate, 0, channelGrantCache.Len())
	for _, grant := range channelGrantCache.GetAll() {
		channelModel, modelOK := channelModelCache.Get(grant.ChannelModelID)
		channelKey, keyOK := channelKeyCache.Get(grant.ChannelKeyID)
		if !modelOK || !keyOK {
			continue
		}
		channel, channelOK := channelCache.Get(channelModel.ChannelID)
		if !channelOK {
			continue
		}
		candidates = append(candidates, model.ChannelGrantCandidate{
			ID:          grant.ID,
			ChannelID:   channel.ID,
			ChannelName: channel.Name,
			ModelName:   channelModel.Name,
			KeyName:     channelKey.Name,
			Protocols:   grant.Protocols,
			Available:   channel.Enabled && channelKey.Enabled,
		})
	}
	// 按渠道, 模型, 凭据三级定序: 分组页按这三级组织候选且不提供排序开关, 顺序须由此处定稿。
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].ChannelID != candidates[j].ChannelID {
			return candidates[i].ChannelID < candidates[j].ChannelID
		}
		if candidates[i].ModelName != candidates[j].ModelName {
			return candidates[i].ModelName < candidates[j].ModelName
		}
		return candidates[i].KeyName < candidates[j].KeyName
	})
	return candidates
}

// channelRefreshCache 从数据库刷新渠道, 凭据, 模型与渠道授权缓存。
func channelRefreshCache(ctx context.Context) error {
	conn := db.GetDB().WithContext(ctx)
	channels := []model.Channel{}
	if err := conn.Find(&channels).Error; err != nil {
		log.Warnf("failed to get channels: %v", err)
		return err
	}
	channelKeys := []model.ChannelKey{}
	if err := conn.Find(&channelKeys).Error; err != nil {
		return err
	}
	channelModels := []model.ChannelModel{}
	if err := conn.Find(&channelModels).Error; err != nil {
		return err
	}
	channelGrants := []model.ChannelGrant{}
	if err := conn.Find(&channelGrants).Error; err != nil {
		return err
	}

	channelCache.Clear()
	channelKeyCache.Clear()
	channelModelCache.Clear()
	channelGrantCache.Clear()
	for _, channel := range channels {
		channelCache.Set(channel.ID, channel)
	}
	for _, channelKey := range channelKeys {
		channelKeyCache.Set(channelKey.ID, channelKey)
	}
	for _, channelModel := range channelModels {
		channelModelCache.Set(channelModel.ID, channelModel)
	}
	for _, grant := range channelGrants {
		channelGrantCache.Set(grant.ID, grant)
	}
	return nil
}

// reloadChannelChildren 重新加载单个渠道的凭据, 模型与渠道授权缓存。
// 存活目标保留缓存中尚未落库的统计, 避免刷新丢失本轮累加。
func reloadChannelChildren(ctx context.Context, channelID int) error {
	conn := db.GetDB().WithContext(ctx)
	channelKeys := []model.ChannelKey{}
	if err := conn.Where("channel_id = ?", channelID).Find(&channelKeys).Error; err != nil {
		return fmt.Errorf("failed to load channel keys: %w", err)
	}
	channelModels := []model.ChannelModel{}
	if err := conn.Where("channel_id = ?", channelID).Find(&channelModels).Error; err != nil {
		return fmt.Errorf("failed to load channel models: %w", err)
	}
	modelIDs := make([]int, 0, len(channelModels))
	for _, channelModel := range channelModels {
		modelIDs = append(modelIDs, channelModel.ID)
	}
	grants := []model.ChannelGrant{}
	if len(modelIDs) > 0 {
		if err := conn.Where("channel_model_id IN ?", modelIDs).Find(&grants).Error; err != nil {
			return fmt.Errorf("failed to load channel grants: %w", err)
		}
	}

	// 先按库内行覆盖再清理消失的行: 配置以库内为准, 统计以缓存为准。
	// 存活行的缓存值含尚未落库的累加, 比库内的行更新, 不能被库内的统计覆盖。
	channelKeyStatsNeedUpdateLock.Lock()
	liveKeys := make(map[int]struct{}, len(channelKeys))
	for _, channelKey := range channelKeys {
		liveKeys[channelKey.ID] = struct{}{}
		if cached, ok := channelKeyCache.Get(channelKey.ID); ok {
			channelKey.StatsMetrics = cached.StatsMetrics
		}
		channelKeyCache.Set(channelKey.ID, channelKey)
	}
	for _, cached := range channelKeyCache.GetAll() {
		if _, live := liveKeys[cached.ID]; cached.ChannelID == channelID && !live {
			channelKeyCache.Del(cached.ID)
		}
	}
	channelKeyStatsNeedUpdateLock.Unlock()

	channelModelStatsNeedUpdateLock.Lock()
	liveModels := make(map[int]struct{}, len(channelModels))
	for _, channelModel := range channelModels {
		liveModels[channelModel.ID] = struct{}{}
		if cached, ok := channelModelCache.Get(channelModel.ID); ok {
			channelModel.StatsMetrics = cached.StatsMetrics
		}
		channelModelCache.Set(channelModel.ID, channelModel)
	}
	for _, cached := range channelModelCache.GetAll() {
		if _, live := liveModels[cached.ID]; cached.ChannelID == channelID && !live {
			channelModelCache.Del(cached.ID)
		}
	}
	channelModelStatsNeedUpdateLock.Unlock()

	// 授权不带统计, 直接按库内行整体替换。
	for _, grantID := range channelGrantIDs(channelID) {
		channelGrantCache.Del(grantID)
	}
	for _, grant := range grants {
		channelGrantCache.Set(grant.ID, grant)
	}
	return nil
}

// channelDetail 把渠道缓存与其凭据, 模型和授权合并为编辑表单所需的完整配置。
// 授权按名称给出而不给主键: 名称在渠道内唯一, 提交时也按名称引用, 读写同一种寻址界面才无需翻译。
// 三个集合字段恒为数组, 空集合也给出, 免得各消费方各自兜底 null; Header 由写入侧保证已是数组。
// 三者均按名称定序: 缓存遍历顺序随机, 而编辑表单不提供排序开关, 顺序须由此处定稿。
func channelDetail(channel model.Channel) model.ChannelDetail {
	detail := model.ChannelDetail{ID: channel.ID, ChannelConfig: channel.ChannelConfig}

	// 云账号 SK 不回传: 只给出"是否已配置"这一事实, 明文仅在提交时单向写入。
	if detail.PlanQuotaSecretAccessKey != "" {
		detail.PlanSecretConfigured = true
		detail.PlanQuotaSecretAccessKey = ""
	}

	detail.Keys = make([]model.ChannelKeyConfig, 0)
	keyNameByID := make(map[int]string)
	for _, channelKey := range channelKeyCache.GetAll() {
		if channelKey.ChannelID == channel.ID {
			detail.Keys = append(detail.Keys, channelKey.ChannelKeyConfig)
			keyNameByID[channelKey.ID] = channelKey.Name
		}
	}
	sort.Slice(detail.Keys, func(i, j int) bool { return detail.Keys[i].Name < detail.Keys[j].Name })

	detail.Models = make([]string, 0)
	modelNameByID := make(map[int]string)
	for _, channelModel := range channelModelCache.GetAll() {
		if channelModel.ChannelID == channel.ID {
			detail.Models = append(detail.Models, channelModel.Name)
			modelNameByID[channelModel.ID] = channelModel.Name
		}
	}
	sort.Strings(detail.Models)

	// 授权按模型主键归属本渠道, 两侧主键在此翻译成名称。
	grants := make([]model.ChannelGrantConfig, 0)
	for _, grant := range channelGrantCache.GetAll() {
		modelName, ok := modelNameByID[grant.ChannelModelID]
		if !ok {
			continue
		}
		keyName, ok := keyNameByID[grant.ChannelKeyID]
		if !ok {
			continue
		}
		grants = append(grants, model.ChannelGrantConfig{ModelName: modelName, KeyName: keyName, Protocols: grant.Protocols})
	}
	sort.Slice(grants, func(i, j int) bool {
		if grants[i].ModelName != grants[j].ModelName {
			return grants[i].ModelName < grants[j].ModelName
		}
		return grants[i].KeyName < grants[j].KeyName
	})
	detail.Grants = grants
	return detail
}

// channelGrantIDs 返回指定渠道下全部渠道授权的主键。
func channelGrantIDs(channelID int) []int {
	grantIDs := make([]int, 0)
	for _, grant := range channelGrantCache.GetAll() {
		if channelModel, ok := channelModelCache.Get(grant.ChannelModelID); ok && channelModel.ChannelID == channelID {
			grantIDs = append(grantIDs, grant.ID)
		}
	}
	return grantIDs
}

// syncChannelKeys 按提交的凭据集合新增, 更新与删除渠道凭据。
// 凭据在渠道内按名称唯一, 名称作为匹配依据; 删除凭据会级联删除其渠道授权。
func syncChannelKeys(tx *gorm.DB, channelID int, requested []model.ChannelKeyConfig) error {
	var existing []model.ChannelKey
	if err := tx.Where("channel_id = ?", channelID).Find(&existing).Error; err != nil {
		return fmt.Errorf("failed to load channel keys: %w", err)
	}
	existingByName := make(map[string]model.ChannelKey, len(existing))
	for _, channelKey := range existing {
		existingByName[channelKey.Name] = channelKey
	}
	for _, requestedKey := range requested {
		if current, ok := existingByName[requestedKey.Name]; ok {
			if current.Key != requestedKey.Key || current.Enabled != requestedKey.Enabled {
				if err := tx.Model(&model.ChannelKey{}).Where("id = ?", current.ID).
					Updates(map[string]any{"key": requestedKey.Key, "enabled": requestedKey.Enabled}).Error; err != nil {
					return fmt.Errorf("failed to update channel key: %w", err)
				}
			}
			delete(existingByName, requestedKey.Name)
			continue
		}
		newKey := model.ChannelKey{ChannelID: channelID, ChannelKeyConfig: requestedKey}
		if err := tx.Create(&newKey).Error; err != nil {
			return fmt.Errorf("failed to create channel key: %w", err)
		}
	}
	deletedKeyIDs := make([]int, 0, len(existingByName))
	for _, channelKey := range existingByName {
		deletedKeyIDs = append(deletedKeyIDs, channelKey.ID)
	}
	if len(deletedKeyIDs) == 0 {
		return nil
	}
	if err := clearActiveItems(tx, grantsOf(tx, "channel_key_id", deletedKeyIDs)); err != nil {
		return err
	}
	if err := tx.Delete(&model.ChannelKey{}, deletedKeyIDs).Error; err != nil {
		return fmt.Errorf("failed to delete channel keys: %w", err)
	}
	return nil
}

// archiveRetiredModels 把即将物理删除的渠道模型统计并进归档账本。
//
// 累加而非覆盖: 同名模型可能反复上下线, 每次删除的账都应计入永久合计, 后一次不能抹掉前一次,
// 故以 (channel_id, name) 为键累加, retired_times 同时加一。
//
// 统计优先取内存缓存: 转发链路在内存累加、定时落库, 库内行可能落后几十秒; 而归档是这份账
// 最后一次被写入的机会, 落后就是永久少账。这与 reloadChannelChildren 覆盖统计时的取舍一致。
func archiveRetiredModels(tx *gorm.DB, retired []model.ChannelModel, at int64) error {
	for _, channelModel := range retired {
		metrics := channelModel.StatsMetrics
		if cached, ok := channelModelCache.Get(channelModel.ID); ok {
			metrics = cached.StatsMetrics
		}
		var archive model.ChannelModelRetired
		err := tx.Where("channel_id = ? AND name = ?", channelModel.ChannelID, channelModel.Name).
			First(&archive).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			archive = model.ChannelModelRetired{
				ChannelID:    channelModel.ChannelID,
				Name:         channelModel.Name,
				StatsMetrics: metrics,
				RetiredAt:    at,
				RetiredTimes: 1,
			}
			if err := tx.Create(&archive).Error; err != nil {
				return fmt.Errorf("failed to create retired channel model archive: %w", err)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("failed to load retired channel model archive: %w", err)
		}
		archive.StatsMetrics.Add(metrics)
		archive.RetiredAt = at
		archive.RetiredTimes++
		if err := tx.Save(&archive).Error; err != nil {
			return fmt.Errorf("failed to update retired channel model archive: %w", err)
		}
	}
	return nil
}

// syncChannelModels 按提交的模型名称集合新增与删除渠道模型。
// 模型在渠道内按名称唯一, 除名称外无可更新字段, 故提交侧直接给名称; 删除模型会级联删除其渠道授权,
// 删除前先把统计并进归档账本, 使"上游下架模型"不连带丢失历史累计。
func syncChannelModels(tx *gorm.DB, channelID int, requested []string) error {
	var existing []model.ChannelModel
	if err := tx.Where("channel_id = ?", channelID).Find(&existing).Error; err != nil {
		return fmt.Errorf("failed to load channel models: %w", err)
	}
	existingByName := make(map[string]model.ChannelModel, len(existing))
	for _, channelModel := range existing {
		existingByName[channelModel.Name] = channelModel
	}
	for _, requestedModel := range requested {
		if _, ok := existingByName[requestedModel]; ok {
			delete(existingByName, requestedModel)
			continue
		}
		if err := tx.Create(&model.ChannelModel{ChannelID: channelID, Name: requestedModel}).Error; err != nil {
			return fmt.Errorf("failed to create channel model: %w", err)
		}
	}
	deletedModelIDs := make([]int, 0, len(existingByName))
	retiredModels := make([]model.ChannelModel, 0, len(existingByName))
	for _, channelModel := range existingByName {
		deletedModelIDs = append(deletedModelIDs, channelModel.ID)
		retiredModels = append(retiredModels, channelModel)
	}
	if len(deletedModelIDs) == 0 {
		return nil
	}
	// 先归档再删除: 统计只挂在这行上, 行一删, 这份账在任何表里都不再可查。
	if err := archiveRetiredModels(tx, retiredModels, time.Now().Unix()); err != nil {
		return err
	}
	if err := clearActiveItems(tx, grantsOf(tx, "channel_model_id", deletedModelIDs)); err != nil {
		return err
	}
	if err := tx.Delete(&model.ChannelModel{}, deletedModelIDs).Error; err != nil {
		return fmt.Errorf("failed to delete channel models: %w", err)
	}
	return nil
}

// syncChannelGrants 按提交的授权集合新增, 更新与删除渠道授权。
// 授权以 (模型, 凭据) 组合唯一, 该组合作为匹配依据; 提交方按名称引用, 名称在此解析为本渠道的主键。
// 凭据与模型已在本事务内先行同步, 故新增的两者在此都能查到, 一次提交即可完成建模型与授权。
func syncChannelGrants(tx *gorm.DB, channelID int, requested []model.ChannelGrantConfig) error {
	var channelModels []model.ChannelModel
	if err := tx.Where("channel_id = ?", channelID).Find(&channelModels).Error; err != nil {
		return fmt.Errorf("failed to load channel models: %w", err)
	}
	modelIDByName := make(map[string]int, len(channelModels))
	modelIDList := make([]int, 0, len(channelModels))
	for _, channelModel := range channelModels {
		modelIDByName[channelModel.Name] = channelModel.ID
		modelIDList = append(modelIDList, channelModel.ID)
	}
	var channelKeys []model.ChannelKey
	if err := tx.Where("channel_id = ?", channelID).Find(&channelKeys).Error; err != nil {
		return fmt.Errorf("failed to load channel keys: %w", err)
	}
	keyIDByName := make(map[string]int, len(channelKeys))
	for _, channelKey := range channelKeys {
		keyIDByName[channelKey.Name] = channelKey.ID
	}

	var existing []model.ChannelGrant
	if len(modelIDList) > 0 {
		if err := tx.Where("channel_model_id IN ?", modelIDList).Find(&existing).Error; err != nil {
			return fmt.Errorf("failed to load channel grants: %w", err)
		}
	}
	type grantKey struct {
		modelID int // 渠道模型主键。
		keyID   int // 渠道凭据主键。
	}
	existingByKey := make(map[grantKey]model.ChannelGrant, len(existing))
	for _, grant := range existing {
		existingByKey[grantKey{grant.ChannelModelID, grant.ChannelKeyID}] = grant
	}

	for _, requestedGrant := range requested {
		modelID, ok := modelIDByName[requestedGrant.ModelName]
		if !ok {
			return fmt.Errorf("channel model %q does not belong to channel %d", requestedGrant.ModelName, channelID)
		}
		keyID, ok := keyIDByName[requestedGrant.KeyName]
		if !ok {
			return fmt.Errorf("channel key %q does not belong to channel %d", requestedGrant.KeyName, channelID)
		}
		if requestedGrant.Protocols == 0 || requestedGrant.Protocols&^definedProtocols != 0 {
			return fmt.Errorf("channel grant protocols %d is empty or contains undefined bits", requestedGrant.Protocols)
		}
		key := grantKey{modelID, keyID}
		if current, ok := existingByKey[key]; ok {
			if current.Protocols != requestedGrant.Protocols {
				if err := tx.Model(&model.ChannelGrant{}).Where("id = ?", current.ID).
					Update("protocols", requestedGrant.Protocols).Error; err != nil {
					return fmt.Errorf("failed to update channel grant: %w", err)
				}
			}
			delete(existingByKey, key)
			continue
		}
		newGrant := model.ChannelGrant{
			ChannelModelID: modelID,
			ChannelKeyID:   keyID,
			Protocols:      requestedGrant.Protocols,
		}
		if err := tx.Create(&newGrant).Error; err != nil {
			return fmt.Errorf("failed to create channel grant: %w", err)
		}
	}

	deletedGrantIDs := make([]int, 0, len(existingByKey))
	for _, grant := range existingByKey {
		deletedGrantIDs = append(deletedGrantIDs, grant.ID)
	}
	if len(deletedGrantIDs) == 0 {
		return nil
	}
	if err := clearActiveItems(tx, deletedGrantIDs); err != nil {
		return err
	}
	if err := tx.Delete(&model.ChannelGrant{}, deletedGrantIDs).Error; err != nil {
		return fmt.Errorf("failed to delete channel grants: %w", err)
	}
	return nil
}

// normalizedPath 去掉协议路径两端空白, 留空时回退到默认路径, 并校验前导斜杠。
// 缺少前导斜杠会与地址拼成错误的上游地址, 在写入前拒绝。
func normalizedPath(value, fallback string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback, nil
	}
	if !strings.HasPrefix(value, "/") {
		return value, fmt.Errorf("channel path %q must start with /", value)
	}
	return value, nil
}

// clearActiveItems 清理引用待删除授权的分组当前项。
// grants 既可以是授权主键切片, 也可以是筛选授权主键的子查询, 由调用方按删除的是授权, 模型还是凭据给出。
func clearActiveItems(tx *gorm.DB, grants any) error {
	itemIDs := tx.Model(&model.GroupItem{}).Select("id").Where("channel_grant_id IN (?)", grants)
	if err := tx.Model(&model.Group{}).
		Where("active_item_id IN (?)", itemIDs).
		Update("active_item_id", 0).Error; err != nil {
		return fmt.Errorf("failed to clear active items: %w", err)
	}
	return nil
}

// grantsOf 返回筛选指定列命中某组主键的授权主键子查询, 供 clearActiveItems 级联定位。
func grantsOf(tx *gorm.DB, column string, ids []int) *gorm.DB {
	return tx.Model(&model.ChannelGrant{}).Select("id").Where(column+" IN ?", ids)
}
