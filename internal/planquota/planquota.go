// Package planquota 编排订阅套餐额度的采集: 取渠道配置、选厂商实现、落库。
//
// 独立成包而不放进 op, 是因为取 HTTP 客户端要读应用代理设置, 而 rhttp 依赖 op:
// 编排逻辑若放在 op 里, op → rhttp → op 直接成环。
package planquota

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/quota"
	"github.com/bestruirui/octopus/internal/rhttp"
	"github.com/charmbracelet/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// VendorVolcengine 是火山方舟的厂商标识, 与渠道配置里的 plan_quota_vendor 对应。
const VendorVolcengine = "volcengine"

// VendorOpencode 是 OpenCode Go 的厂商标识。
// 它不需要另填凭证: 额度接口与推理共用渠道里的第一条启用 key, 因此选它之后 AK/SK 两组留空即可。
const VendorOpencode = "opencode"

// VendorDeepseek 是 DeepSeek 官方账户的余额。
// 这里采的不是订阅套餐, 而是账户余额: 按量计费没有窗口, 只有一个金额。
// 与 OpenCode 一样不需要另填凭证, 直接用渠道里的推理 key。
const VendorDeepseek = "deepseek"

// providers 是已支持的厂商实现。新增一家只需在此登记, 渠道配置改厂商标识即可生效。
var providers = map[string]quota.Provider{
	VendorVolcengine: quota.VolcengineProvider{},
	VendorOpencode:   quota.OpencodeProvider{},
	VendorDeepseek:   quota.DeepSeekProvider{},
}

// refreshLocks 让同一渠道的采集串行: 定时任务与手动刷新可能同时打到同一渠道,
// 两个请求都带签名与配额消耗, 并发没有收益。
var refreshLocks sync.Map // map[int]*sync.Mutex

func lockFor(channelID int) *sync.Mutex {
	actual, _ := refreshLocks.LoadOrStore(channelID, &sync.Mutex{})
	return actual.(*sync.Mutex)
}

// Get 返回渠道最近一次采集结果; 从未采集过时返回 nil 而非错误。
func Get(channelID int) (*model.ChannelPlanQuota, error) {
	var row model.ChannelPlanQuota
	err := db.GetDB().Where("channel_id = ?", channelID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// Item 是列表视图的一条: 额度快照外加渠道名与启停, 供首页一屏看完所有套餐。
type Item struct {
	model.ChannelPlanQuota
	ChannelName string `json:"channel_name"`
	Enabled     bool   `json:"enabled"`
}

// List 返回启用中渠道的套餐额度, 按渠道主键排序。
// 渠道删除后其额度行可能残留, 取不到渠道即跳过, 不让孤儿行出现在首页。
func List() ([]Item, error) {
	var rows []model.ChannelPlanQuota
	if err := db.GetDB().Order("channel_id").Find(&rows).Error; err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(rows))
	for _, row := range rows {
		channel, err := op.ChannelGet(row.ChannelID)
		if err != nil {
			continue
		}
		// 关掉采集(vendor 清空)或禁用的渠道不返回(2026-12-29 补禁用分支): 采集行还在库里,
		// 但它已不再更新(禁用渠道连采集任务都不进, 见 op.ChannelPlanQuotaTargets),
		// 首页继续展示"尚未采集"/过期数据只会误导, 还逼着用户手动清空采集配置才能让其消失。
		if channel.PlanQuotaVendor == "" || !channel.Enabled {
			continue
		}
		items = append(items, Item{
			ChannelPlanQuota: row,
			ChannelName:      channel.Name,
			Enabled:          channel.Enabled,
		})
	}
	return items, nil
}

// Refresh 采集一个渠道的套餐额度并落库。
//
// 采集失败不清空上次的成功数据: 网络抖动或临时 5xx 时把面板清空, 比显示一份略旧的数据更误导。
// 失败只更新 error 与 fetched_at, windows 与 synced_at 保持上一次成功的值, 由界面提示数据可能已过期。
func Refresh(ctx context.Context, channel model.Channel) error {
	mu := lockFor(channel.ID)
	mu.Lock()
	defer mu.Unlock()

	if channel.PlanQuotaVendor == "" {
		return nil
	}
	provider, ok := providers[channel.PlanQuotaVendor]
	if !ok {
		return saveFailure(channel, fmt.Errorf("unsupported plan quota vendor %q", channel.PlanQuotaVendor))
	}

	client, release, err := httpClientFor(channel)
	if err != nil {
		return saveFailure(channel, err)
	}
	defer release()

	cred := quota.Credential{
		AccessKeyID:     channel.PlanQuotaAccessKeyID,
		SecretAccessKey: channel.PlanQuotaSecretAccessKey,
		Kind:            planKind(channel.PlanQuotaKind),
	}
	// OpenCode 与 DeepSeek 的额度/余额接口都认推理 key, 不需要用户再填一遍:
	// 直接取渠道里第一条启用的凭据。多条凭据时只查第一条 —— 上游的额度与余额都是账户级共享,
	// 各 key 查到的不是相加关系, 逐条查没有意义。
	if channel.PlanQuotaVendor == VendorOpencode || channel.PlanQuotaVendor == VendorDeepseek {
		key, ok := op.ChannelKeyFirst(channel.ID)
		if !ok {
			return saveFailure(channel, fmt.Errorf("%s plan quota: channel has no enabled key", channel.PlanQuotaVendor))
		}
		cred.APIKey = key.Key
	}
	snapshot, err := provider.Fetch(ctx, client, cred)
	if err != nil {
		return saveFailure(channel, err)
	}
	return saveSuccess(channel, snapshot)
}

// planKind 把渠道配置里的套餐类型翻成 quota 包的常量; 留空按 Agent Plan 处理,
// 因为当前只实现了这一种, 让用户少填一个字段。
func planKind(raw string) string {
	if raw == "" {
		return quota.KindAgentPlan
	}
	return raw
}

// httpClientFor 按渠道的代理配置取客户端, 与转发、探测两处的取法一致。
// 返回的 release 只在客户端是本次新建时需要释放其空闲连接。
func httpClientFor(channel model.Channel) (*http.Client, func(), error) {
	if !channel.Proxy {
		client, err := rhttp.Direct()
		return client, func() {}, err
	}
	if channel.ChannelProxy == "" {
		client, err := rhttp.Proxy()
		return client, func() {}, err
	}
	client, err := rhttp.New(channel.ChannelProxy)
	if err != nil {
		return nil, func() {}, err
	}
	// 渠道专用代理的客户端是本次新建的, 用完必须关掉空闲连接, 否则会随丢弃的 Transport 残留到超时。
	return client, client.CloseIdleConnections, nil
}

func saveSuccess(channel model.Channel, snapshot *quota.Snapshot) error {
	now := time.Now().Unix()
	windows := make([]model.PlanQuotaWindow, 0, len(snapshot.Windows))
	for _, window := range snapshot.Windows {
		windows = append(windows, model.PlanQuotaWindow{
			Key:     string(window.Key),
			Used:    window.Used,
			Total:   window.Total,
			Percent: window.Percent,
			ResetAt: window.ResetAt,
		})
	}

	balances := make([]model.PlanQuotaBalance, 0, len(snapshot.Balances))
	for _, balance := range snapshot.Balances {
		balances = append(balances, model.PlanQuotaBalance{
			Currency: balance.Currency,
			Total:    balance.Total,
			Granted:  balance.Granted,
			ToppedUp: balance.ToppedUp,
		})
	}

	row := model.ChannelPlanQuota{
		ChannelID:        channel.ID,
		Vendor:           channel.PlanQuotaVendor,
		Kind:             channel.PlanQuotaKind,
		PlanName:         snapshot.PlanName,
		FetchedAt:        now,
		SyncedAt:         now,
		Error:            "",
		Windows:          windows,
		Balances:         balances,
		AccountAvailable: snapshot.AccountAvailable,
	}
	return db.GetDB().Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "channel_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"vendor", "kind", "plan_name", "fetched_at", "synced_at", "error", "windows",
			"balances", "account_available",
		}),
	}).Create(&row).Error
}

func saveFailure(channel model.Channel, cause error) error {
	now := time.Now().Unix()
	message := cause.Error()
	if len(message) > 500 {
		message = message[:500]
	}

	row := model.ChannelPlanQuota{
		ChannelID: channel.ID,
		Vendor:    channel.PlanQuotaVendor,
		Kind:      channel.PlanQuotaKind,
		FetchedAt: now,
		Error:     message,
	}
	// 只覆盖这两列: 上一次成功的 windows 与 synced_at 必须留着, 界面据此区分"没配过"和"这次没刷上"。
	if err := db.GetDB().Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "channel_id"}},
		DoUpdates: clause.Assignments(map[string]any{"fetched_at": now, "error": message}),
	}).Create(&row).Error; err != nil {
		return fmt.Errorf("%w (also failed to record the error: %v)", cause, err)
	}
	return cause
}

// SyncAll 采集全部配置了额度的渠道, 返回实际采集的渠道数。
// 单渠道失败不影响其他渠道, 错误已落库并记一条告警日志。
//
// 并发跑而不是逐个来: 每家厂商各自签名与建连, 一次请求约几百毫秒到一秒,
// 首页的刷新按钮要等它返回, 串行会让渠道一多就转很久。上限 4 是保守值,
// 控制面接口通常有频控, 一起打过去容易被判成异常流量。
func SyncAll(ctx context.Context) int {
	targets := op.ChannelPlanQuotaTargets()
	if len(targets) == 0 {
		return 0
	}

	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, channel := range targets {
		wg.Add(1)
		sem <- struct{}{}
		go func(channel model.Channel) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := Refresh(ctx, channel); err != nil {
				log.Warnf("plan quota sync failed, channel %d (%s): %v", channel.ID, channel.Name, err)
			}
		}(channel)
	}
	wg.Wait()
	return len(targets)
}
