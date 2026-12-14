package model

import (
	"fmt"
	"net/url"
	"strconv"

	"github.com/dlclark/regexp2"
)

type SettingKey string

// 转发日志正文的存储粒度, 即 relay_log_content_mode 的取值。
//
// 背景: agent loop 客户端每一轮都把完整历史重新发一遍, 存全量等于按轮数平方膨胀
// (实测 1.9 万条请求吃掉 6.5G, 单条均值 254KB, 其中九成是重复携带的历史)。
// 三种粒度的取舍:
//   - full:  与改前完全一致, 存原始请求体。排查最省事, 空间最贵。
//   - delta: 只存"最后一条 assistant 之后"的消息, 即本轮真正新增的部分。
//     首轮请求、非 chat 结构(embeddings 等)、畸形 JSON 一律退回全量,
//     所以最坏情况等同于 full, 不会比现状更差。
//   - off:   请求与响应正文都不落库, 只留元数据(账本语义)。
const (
	RelayLogContentModeFull  = "full"
	RelayLogContentModeDelta = "delta"
	RelayLogContentModeOff   = "off"
)

const (
	SettingKeyProxyURL                SettingKey = "proxy_url"
	SettingKeyStatsSaveInterval       SettingKey = "stats_save_interval"        // 将统计信息写入数据库的周期(分钟)
	SettingKeyModelInfoUpdateInterval SettingKey = "model_info_update_interval" // 模型信息更新间隔(小时)
	SettingKeyCORSAllowOrigins        SettingKey = "cors_allow_origins"         // 跨域白名单(逗号分隔, 如 "example.com,example2.com"). 为空不允许跨域, "*"允许所有
	SettingKeyHealthCheckInterval     SettingKey = "health_check_interval"      // 渠道健康检查周期(分钟), 0 表示关闭
	SettingKeyHealthFailThreshold     SettingKey = "health_fail_threshold"      // 渠道连续健康检查失败多少次后自动禁用
	SettingKeyRelayLogKeepEnabled     SettingKey = "relay_log_keep_enabled"     // 是否保留历史转发日志(关闭时仅内存保留最近若干条)
	SettingKeyRelayLogKeepPeriod      SettingKey = "relay_log_keep_period"      // 历史日志保留天数, 超期由周期任务清理
	SettingKeyRelayLogContentMode     SettingKey = "relay_log_content_mode"     // 日志正文存储粒度: full/delta/off, 默认 delta
	SettingKeyModelFilter             SettingKey = "model_filter"               // 渠道拉取模型列表时的全局过滤正则; 留空表示不过滤
	SettingKeyGroupProbeEnabled       SettingKey = "group_probe_enabled"        // 是否定时探测分组成员可用性(6-12 小时随机一轮); 默认关闭
	SettingKeyGrantProbeKeepDays      SettingKey = "grant_probe_keep_days"      // 探测历史保留天数, 0 表示不清理; 与转发日志保留期互不影响
	// SettingKeyAuthSecret 是面板登录 token 的签名密钥。首次启动生成、此后固定, 不再由用户名密码派生:
	// 那样改一次密码或恢复一次备份就会让所有已登录设备同时失效, 用户表现为"更新完/改完密码就全掉线"。
	SettingKeyAuthSecret SettingKey = "auth_secret"
)

type Setting struct {
	Key   SettingKey `json:"key" gorm:"primaryKey"`
	Value string     `json:"value" gorm:"not null"`
}

func DefaultSettings() []Setting {
	return []Setting{
		{Key: SettingKeyProxyURL, Value: ""},
		{Key: SettingKeyStatsSaveInterval, Value: "10"},                       // 默认10分钟保存一次统计信息
		{Key: SettingKeyCORSAllowOrigins, Value: ""},                          // CORS 默认不允许跨域，设置为 "*" 才允许所有来源
		{Key: SettingKeyModelInfoUpdateInterval, Value: "24"},                 // 默认24小时更新一次模型信息
		{Key: SettingKeyHealthCheckInterval, Value: "30"},                     // 默认30分钟健康检查一次渠道, 0 表示关闭
		{Key: SettingKeyHealthFailThreshold, Value: "3"},                      // 默认连续失败3次自动禁用渠道
		{Key: SettingKeyRelayLogKeepEnabled, Value: "true"},                   // 默认保留历史日志
		{Key: SettingKeyRelayLogKeepPeriod, Value: "7"},                       // 默认日志保存7天
		{Key: SettingKeyRelayLogContentMode, Value: RelayLogContentModeDelta}, // 默认只存本轮新增: agent loop 每轮重发完整历史, 全量落库会按轮数平方膨胀
		{Key: SettingKeyModelFilter, Value: ""},                               // 默认不过滤模型
		{Key: SettingKeyGroupProbeEnabled, Value: "false"},                    // 默认不自动探测: 探测会产生真实上游请求与配额消耗, 由人工开启
		{Key: SettingKeyGrantProbeKeepDays, Value: "90"},                      // 探测历史默认留 90 天: 体量极小, 保留三个月的对比窗口更有用
		// 留空表示"尚未生成", 由 auth 包在首次签发 token 时生成随机值并写回。
		{Key: SettingKeyAuthSecret, Value: ""},
	}
}

func (s *Setting) Validate() error {
	switch s.Key {
	case SettingKeyModelInfoUpdateInterval:
		_, err := strconv.Atoi(s.Value)
		if err != nil {
			return fmt.Errorf("model info update interval must be an integer")
		}
		return nil
	case SettingKeyHealthCheckInterval:
		_, err := strconv.Atoi(s.Value)
		if err != nil {
			return fmt.Errorf("health check interval must be an integer")
		}
		return nil
	case SettingKeyHealthFailThreshold:
		_, err := strconv.Atoi(s.Value)
		if err != nil {
			return fmt.Errorf("health fail threshold must be an integer")
		}
		return nil
	case SettingKeyRelayLogKeepPeriod:
		_, err := strconv.Atoi(s.Value)
		if err != nil {
			return fmt.Errorf("relay log keep period must be an integer")
		}
		return nil
	case SettingKeyRelayLogKeepEnabled:
		if s.Value != "true" && s.Value != "false" {
			return fmt.Errorf("relay log keep enabled must be true or false")
		}
		return nil
	case SettingKeyRelayLogContentMode:
		switch s.Value {
		case RelayLogContentModeFull, RelayLogContentModeDelta, RelayLogContentModeOff:
			return nil
		}
		return fmt.Errorf("relay log content mode must be full, delta or off")
	case SettingKeyGroupProbeEnabled:
		if s.Value != "true" && s.Value != "false" {
			return fmt.Errorf("group probe enabled must be true or false")
		}
		return nil
	case SettingKeyGrantProbeKeepDays:
		days, err := strconv.Atoi(s.Value)
		if err != nil {
			return fmt.Errorf("grant probe keep days must be an integer")
		}
		if days < 0 {
			return fmt.Errorf("grant probe keep days must not be negative")
		}
		return nil
	case SettingKeyModelFilter:
		if s.Value == "" {
			return nil
		}
		// 与渠道侧过滤同用 ECMAScript 方言校验, 避免设置能存但拉取时编译失败。
		if _, err := regexp2.Compile(s.Value, regexp2.ECMAScript); err != nil {
			return fmt.Errorf("model filter regex is invalid: %w", err)
		}
		return nil
	case SettingKeyProxyURL:
		if s.Value == "" {
			return nil
		}
		parsedURL, err := url.Parse(s.Value)
		if err != nil {
			return fmt.Errorf("proxy URL is invalid: %w", err)
		}
		validSchemes := map[string]bool{
			"http":    true,
			"https":   true,
			"socks5":  true,
			"socks5h": true,
		}
		if !validSchemes[parsedURL.Scheme] {
			return fmt.Errorf("proxy URL scheme must be http, https, socks5, or socks5h")
		}
		if parsedURL.Host == "" {
			return fmt.Errorf("proxy URL must have a host")
		}
		return nil
	}

	return nil
}
