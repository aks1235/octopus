// Package quota 采集上游订阅套餐的额度用量。
//
// 套餐额度和网关自身的统计是两套口径: 前者是云厂商控制面上的真实余量(火山按 AFP 计,
// 阿里云按 Credits 计), 后者是本网关按 token 累计的估算。两者不能互相扣减, 展示时也必须分开。
package quota

import (
	"context"
	"net/http"
)

// WindowKey 是窗口的稳定标识。展示用的文案由前端按语言给出, 后端只给 key。
type WindowKey string

const (
	WindowFiveHour WindowKey = "5h"    // 5 小时滚动窗口。
	WindowWeekly   WindowKey = "week"  // 周窗口。
	WindowMonthly  WindowKey = "month" // 订阅月窗口。
)

// 套餐类型。决定调用哪个 Action 以及如何解析响应。
const (
	KindAgentPlan  = "agent_plan"  // 火山方舟 Agent Plan, 走 GetAFPUsage。
	KindCodingPlan = "coding_plan" // 火山方舟 Coding Plan, 走 GetCodingPlanUsage。
)

// Window 是一个计量窗口的归一化结果。
type Window struct {
	Key     WindowKey `json:"key"`
	Used    float64   `json:"used"`     // 窗口内已用量, 单位随厂商(AFP/Credits)。
	Total   float64   `json:"total"`    // 窗口总配额, 同上。
	Percent float64   `json:"percent"`  // 已用百分比, 0-100。
	ResetAt int64     `json:"reset_at"` // 下次重置的 unix 秒; 0 表示该窗口未排定重置。
}

// Snapshot 是一次采集的完整结果。
//
// 两种形态互斥: 订阅套餐给窗口(火山/OpenCode), 按量账户给余额(DeepSeek)。
// 余额没有重置周期、也没有总量, 硬塞进 Window 会把百分比与金额混成一套口径。
type Snapshot struct {
	PlanName string   `json:"plan_name"` // 套餐档位, 如 Medium; 厂商不返回时为空。
	Windows  []Window `json:"windows"`   // 套餐窗口; 余额账户为空。

	// Balances 是按币种列的账户余额(目前只有 DeepSeek); 空表示该厂商不提供余额。
	Balances []Balance `json:"balances"`
	// AccountAvailable 是账户当前能否调用 API; 只在 Balances 非空时有意义。
	AccountAvailable bool `json:"account_available"`
}

// Balance 是一种货币的账户余额。
// 金额保留上游返回的字符串: 余额不参与运算, 转成浮点只会引入精度误差与科学计数法。
type Balance struct {
	Currency string `json:"currency"`
	Total    string `json:"total"`
	Granted  string `json:"granted"`
	ToppedUp string `json:"topped_up"`
}

// Credential 是采集套餐额度所需的凭证。
//
// 两种形态并存: 火山这类云厂商的用量在控制面上, 推理 key 调不通, 必须用账号级 AK/SK 签名
// (实测报 "GetAFPUsage requires Volcengine Ark SSO STS"); OpenCode 这类订阅制服务则把额度接口
// 和推理挂在同一个 key 上, 直接 Bearer 即可。各 Provider 只读自己需要的那一组。
type Credential struct {
	AccessKeyID     string
	SecretAccessKey string
	APIKey          string // 额度与推理共用一把 key 的厂商使用; 目前是 OpenCode Go。
	Kind            string // KindAgentPlan 或 KindCodingPlan。
}

// Provider 采集某家厂商某个套餐的额度。
// 返回空 Windows 且无错误表示账号下没有生效中的套餐, 不是失败。
//
// HTTP 客户端由调用方注入: 代理选择依赖应用设置, 而设置读取在 op 包, 本包若自行取客户端会与 op 成环。
type Provider interface {
	Fetch(ctx context.Context, client *http.Client, cred Credential) (*Snapshot, error)
}
