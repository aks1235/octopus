package model

import (
	"fmt"
	"net/url"
	"strconv"

	"github.com/dlclark/regexp2"
)

type SettingKey string

const (
	SettingKeyProxyURL                SettingKey = "proxy_url"
	SettingKeyStatsSaveInterval       SettingKey = "stats_save_interval"        // 将统计信息写入数据库的周期(分钟)
	SettingKeyModelInfoUpdateInterval SettingKey = "model_info_update_interval" // 模型信息更新间隔(小时)
	SettingKeyCORSAllowOrigins        SettingKey = "cors_allow_origins"         // 跨域白名单(逗号分隔, 如 "example.com,example2.com"). 为空不允许跨域, "*"允许所有
	SettingKeyHealthCheckInterval     SettingKey = "health_check_interval"      // 渠道健康检查周期(分钟), 0 表示关闭
	SettingKeyHealthFailThreshold     SettingKey = "health_fail_threshold"      // 渠道连续健康检查失败多少次后自动禁用
	SettingKeyRelayLogKeepEnabled     SettingKey = "relay_log_keep_enabled"     // 是否保留历史转发日志(关闭时仅内存保留最近若干条)
	SettingKeyRelayLogKeepPeriod      SettingKey = "relay_log_keep_period"      // 历史日志保留天数, 超期由周期任务清理
	SettingKeyModelFilter             SettingKey = "model_filter"               // 渠道拉取模型列表时的全局过滤正则; 留空表示不过滤
	SettingKeyGroupProbeEnabled       SettingKey = "group_probe_enabled"        // 是否定时探测分组成员可用性(6-12 小时随机一轮); 默认关闭
	SettingKeyGrantProbeKeepDays      SettingKey = "grant_probe_keep_days"      // 探测历史保留天数, 0 表示不清理; 与转发日志保留期互不影响
	SettingKeyOfficialProbeHour       SettingKey = "official_probe_hour"        // 官方渠道每日探测的触发小时(0-23, 本地时区); 官方渠道只在这一次被探测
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
		{Key: SettingKeyStatsSaveInterval, Value: "10"},       // 默认10分钟保存一次统计信息
		{Key: SettingKeyCORSAllowOrigins, Value: ""},          // CORS 默认不允许跨域，设置为 "*" 才允许所有来源
		{Key: SettingKeyModelInfoUpdateInterval, Value: "24"}, // 默认24小时更新一次模型信息
		{Key: SettingKeyHealthCheckInterval, Value: "30"},     // 默认30分钟健康检查一次渠道, 0 表示关闭
		{Key: SettingKeyHealthFailThreshold, Value: "3"},      // 默认连续失败3次自动禁用渠道
		{Key: SettingKeyRelayLogKeepEnabled, Value: "true"},   // 默认保留历史日志
		{Key: SettingKeyRelayLogKeepPeriod, Value: "7"},       // 默认日志保存7天
		{Key: SettingKeyModelFilter, Value: ""},               // 默认不过滤模型
		{Key: SettingKeyGroupProbeEnabled, Value: "false"},    // 默认不自动探测: 探测会产生真实上游请求与配额消耗, 由人工开启
		{Key: SettingKeyGrantProbeKeepDays, Value: "90"},      // 探测历史默认留 90 天: 体量极小, 保留三个月的对比窗口更有用
		{Key: SettingKeyOfficialProbeHour, Value: "3"},        // 默认凌晨 3 点: 白天把额度留给真实请求, 夜里也避开通勤时段的上游抖动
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
	case SettingKeyOfficialProbeHour:
		hour, err := strconv.Atoi(s.Value)
		if err != nil {
			return fmt.Errorf("official probe hour must be an integer")
		}
		if hour < 0 || hour > 23 {
			return fmt.Errorf("official probe hour must be between 0 and 23")
		}
		return nil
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
