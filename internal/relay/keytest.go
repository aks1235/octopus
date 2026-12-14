package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/charmbracelet/log"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

// keyTestTimeout 单次测试请求的上游等待上限: 15 秒拿不到可解析响应即按超时计。
const keyTestTimeout = 15 * time.Second

// keyTestMaxTokens 单次测试请求的生成上限, 给上游足够空间完整回答简单问题。
const keyTestMaxTokens int64 = 8192

// keyTestReasoningEffort 探测请求固定带的思考等级: none。
// 探测只要一句能验证"通不通"的答复, 不需要模型先"想" —— 实测一次探测 71 个输出 token 里 65 个是思考,
// 关掉之后这部分额度就省下来了。各协议由出站转换器各自映射(Gemini 转 thinkingBudget=0 等)。
const keyTestReasoningEffort = "none"

// probeReasoningRejected 记录"加了关思考参数就报 400"的渠道, 后续探测不再带它。
// 有些上游只认自己的思考开关, 多传一个字段直接拒绝; 记下来避免每次探测都多打一次失败请求。
// 只在进程内记: 重启后重新试一轮, 跨版本的上游支持情况会变, 不值得持久化。
var probeReasoningRejected sync.Map // channelID -> struct{}

// keyTestMaxErrorLength 失败原因的截断上限, 与 probe 包同值: 部分上游报错是整页 HTML, 全文带进结果无用。
const keyTestMaxErrorLength = 200

const keyTestMaxLogBodyLength = 16 * 1024

// keyTestUsage 累计一次测试内所有上游请求的用量。
// 测试会对同一成员按协议位逐个试, 先失败的那几次也可能已经产生 token(上游读完请求才超时/断开),
// 只记成功那一次会低报, 故全部累加。用途是回答"探测到底吃掉了多少额度", 不参与业务统计。
type keyTestUsage struct {
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64
	WriteCachedToken int64
}

// add 累加一次上游响应的用量; usage 为 nil 表示这次没有可用的用量信息(如报错响应)。
func (u *keyTestUsage) add(usage *llm.Usage) {
	if usage == nil {
		return
	}
	u.PromptTokens += usage.PromptTokens
	u.CompletionTokens += usage.CompletionTokens
	if usage.PromptTokensDetails != nil {
		u.CachedTokens += usage.PromptTokensDetails.CachedTokens
		u.WriteCachedToken += usage.PromptTokensDetails.WriteCachedTokens
	}
}

// llmUsage 转成转发链路同一个 llm.Usage, 供 usageMetrics 按价目表算钱; 无用量时返回 nil。
func (u keyTestUsage) llmUsage() *llm.Usage {
	if u.PromptTokens == 0 && u.CompletionTokens == 0 {
		return nil
	}
	usage := &llm.Usage{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		TotalTokens:      u.PromptTokens + u.CompletionTokens,
	}
	if u.CachedTokens > 0 || u.WriteCachedToken > 0 {
		usage.PromptTokensDetails = &llm.PromptTokensDetails{
			CachedTokens:      u.CachedTokens,
			WriteCachedTokens: u.WriteCachedToken,
		}
	}
	return usage
}

// keyTestClientName / keyTestUserAgent 测试请求在转发日志里的固定标识:
// 与 claude-code 等客户端标识同字段同位置, 日志页由此一眼区分人工测试与真实转发。
const keyTestClientName = model.ClientNamePanelTest

const keyTestUserAgent = "octopus-key-test"

// groupTestClientName / groupTestUserAgent 分组成员测试在转发日志里的固定标识:
// 与渠道面板测试、真实转发在 client_name 与 user_agent 两个维度均可区分。
const groupTestClientName = model.ClientNameGroupTest

// ProbeClientName / ProbeUserAgent 定时探测的固定标识: 与人工"分组测试"区分开,
// 否则日志里分不出这条请求是人点的还是定时跑出来的, 统计排除也会漏掉一类。
const (
	ProbeClientName = model.ClientNameScheduledProbe
	ProbeUserAgent  = "octopus-probe"
)

// testClientNameKey 把日志来源标识经 ctx 传给各成员测试, 避免为它改动一串函数签名。
type testClientNameKey struct{}

// withTestClientName 给本轮测试指定日志来源标识; 未指定时按人工"分组测试"记。
func withTestClientName(ctx context.Context, clientName, userAgent string) context.Context {
	return context.WithValue(ctx, testClientNameKey{}, [2]string{clientName, userAgent})
}

// WithProbeClientName 把本轮成员测试的日志来源标识标成"定时探测"(供 task 侧调用)。
func WithProbeClientName(ctx context.Context) context.Context {
	return withTestClientName(ctx, ProbeClientName, ProbeUserAgent)
}

// testClientNameOf 取本轮测试的日志来源标识。
func testClientNameOf(ctx context.Context) (string, string) {
	if pair, ok := ctx.Value(testClientNameKey{}).([2]string); ok && pair[0] != "" {
		return pair[0], pair[1]
	}
	return groupTestClientName, groupTestUserAgent
}

const groupTestUserAgent = "octopus-group-test"

// groupTestConcurrency 分组成员测试的并发上限: 成员常跨渠道, 串行会让慢渠道拖住整组
// (实测单成员测试可达十几秒), 上限 4 兼顾上游压力与整组耗时。
const groupTestConcurrency = 4

// keyTestProtocols 是完整探测按序尝试的出站协议位: 优先 Chat, 再 Responses, 再 Anthropic Messages,
// 最后 System One(决策协议, 只有明确授权的模型才会走到)。
// 渠道各协议端点是否真实可用只有发请求才知道, 任一协议成功即判连通, 全部失败才汇总报错。
var keyTestProtocols = []model.Protocol{
	model.ProtocolOpenAIChatCompletion,
	model.ProtocolOpenAIResponse,
	model.ProtocolAnthropicMessage,
	model.ProtocolTypeSafeSystemOne,
}

// TestChannelKey 按渠道配置与凭据对每个模型发起最小真实请求, 返回逐模型的连通性结果并逐模型落一条测试日志。
// 请求经 buildOutbound 构造出站转换器, 与转发链路共用同一套地址拼接与凭据注入, 由此测到的可用性
// 即真实转发时的可用性。协议位优先取授权里"模型 x 凭据"的实际位: 有授权时只试授权协议,
// 查不到或位里没有已知协议才回退全协议位 —— 合成的临时授权不查库也不落库, 与凭据探测
// "两侧都试、任一成功即健康"的宽容判定同一思路。
// 模型之间串行执行: 测试由人工触发且产生真实计费消耗, 串行既控制压力也保证结果顺序与提交一致。
func TestChannelKey(ctx context.Context, channel model.Channel, key, keyName string, models []string, grants []model.ChannelGrantConfig) []model.ChannelKeyTestResult {
	channelKey := model.ChannelKey{ChannelKeyConfig: model.ChannelKeyConfig{Name: keyName, Key: key}}
	results := make([]model.ChannelKeyTestResult, 0, len(models))
	for _, modelName := range models {
		if ctx.Err() != nil {
			// 客户端已断开, 剩余模型不再发往上游, 按取消摘要逐个记失败, 日志与结果行一一对应。
			result := model.ChannelKeyTestResult{ModelName: modelName, Error: ctx.Err().Error()}
			results = append(results, result)
			keyTestLogFinalize(channel, channelKey, modelName, result.Error, keyTestClientName, keyTestUserAgent, nil, "", "", 0, nil)
			continue
		}
		protocols := keyTestModelProtocols(grants, modelName, keyName)
		startedAt := time.Now()
		usage := &keyTestUsage{}
		result, attempts, requestContent, responseContent := testChannelKeyModel(ctx, channel, channelKey, modelName, protocols, usage)
		results = append(results, result)
		keyTestLogFinalize(channel, channelKey, modelName, result.Error, keyTestClientName, keyTestUserAgent, attempts, requestContent, responseContent, time.Since(startedAt).Milliseconds(), usage)
	}
	return results
}

// keyTestModelProtocols 定出单个模型的试测协议序列: 取授权里"模型 x 凭据"的实际协议位
// (同一组合出现多条时取并集)并按尝试优先级展开; 查不到授权或位里没有已知协议时回退全协议位,
// 不因授权缺失或异常而漏测。
func keyTestModelProtocols(grants []model.ChannelGrantConfig, modelName, keyName string) []model.Protocol {
	var mask model.Protocol
	for _, grant := range grants {
		if grant.ModelName == modelName && grant.KeyName == keyName {
			mask |= grant.Protocols
		}
	}
	return protocolsOfMask(mask)
}

// protocolsOfMask 按位掩码过滤试测协议序列, 保持 keyTestProtocols 的既定顺序;
// 位里没有已知协议时回退全协议位, 不因授权缺失或异常而漏测。
func protocolsOfMask(mask model.Protocol) []model.Protocol {
	protocols := make([]model.Protocol, 0, len(keyTestProtocols))
	for _, protocol := range keyTestProtocols {
		if mask&protocol != 0 {
			protocols = append(protocols, protocol)
		}
	}
	if len(protocols) == 0 {
		return keyTestProtocols
	}
	return protocols
}

// testChannelKeyModel 对单个模型按给定协议逐个试测: 任一协议成功即成功并记录该协议,
// 全部失败时聚合各协议的错误摘要并截断, 界面上由此可直接看到每侧的原因。
// 每次真实发往上游的请求记一条 ChannelAttempt, 供测试日志回放"试了哪些协议端点"。
func testChannelKeyModel(ctx context.Context, channel model.Channel, channelKey model.ChannelKey, modelName string, protocols []model.Protocol, usage *keyTestUsage) (model.ChannelKeyTestResult, []model.ChannelAttempt, string, string) {
	result, attempts, _, requestContent, responseContent := testChannelKeyModelWithTimeout(ctx, channel, channelKey, modelName, protocols, keyTestTimeout, usage)
	return result, attempts, requestContent, responseContent
}

func testChannelKeyModelWithTimeout(ctx context.Context, channel model.Channel, channelKey model.ChannelKey, modelName string, protocols []model.Protocol, attemptTimeout time.Duration, usage *keyTestUsage) (model.ChannelKeyTestResult, []model.ChannelAttempt, bool, string, string) {
	result := model.ChannelKeyTestResult{ModelName: modelName}
	failures := make([]string, 0, len(protocols))
	attempts := make([]model.ChannelAttempt, 0, len(protocols))
	requestBodies := make([]loggedTestRequest, 0, len(protocols))
	responseBodies := make([]loggedTestResponse, 0, len(protocols))
	timedOut := false
	for _, protocol := range protocols {
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err().Error())
			timedOut = timedOut || errors.Is(ctx.Err(), context.DeadlineExceeded)
			break
		}
		// 单协议位的临时授权使 buildOutbound 恒命中透传分支, 返回的即本协议的出站转换器。
		grant := model.ChannelGrant{Protocols: protocol}
		outbound, _, _, err := buildOutbound(channel, grant, channelKey, protocol)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		attemptStartedAt := time.Now()
		attemptCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		requestBody, responseBody, sendErr := sendKeyTestRequest(attemptCtx, channel, outbound, modelName, usage)
		err = sendErr
		if err == nil {
			// 探测口径比转发更严: 200 但正文为空(含命中输出上限)算这一协议没答出来。
			// 转发链容忍截断是因为"客户端要长输出被截断"是正常语义; 探测问的是"能不能答出 1+1",
			// 8192 上限还没吐正文就说明它在思考里空转, 标成可用就是假绿。
			if reason := emptyAnswerReasonWith(keyTestFormat(protocol), responseBody, false); reason != "" {
				err = fmt.Errorf("upstream returned no answer: %s", reason)
			}
		}
		if len(requestBody) > 0 {
			requestBodies = append(requestBodies, loggedTestRequest{Protocol: keyTestProtocolName(protocol), Body: requestBody})
		}
		if len(responseBody) > 0 {
			responseBodies = append(responseBodies, loggedTestResponse{Protocol: keyTestProtocolName(protocol), Body: string(responseBody)})
		}
		attemptTimedOut := errors.Is(attemptCtx.Err(), context.DeadlineExceeded)
		cancel()
		attempt := model.ChannelAttempt{
			ChannelID:        channel.ID,
			ChannelName:      channel.Name,
			ChannelKeyRemark: keyTestProtocolName(protocol),
			ModelName:        modelName,
			AttemptNum:       len(attempts) + 1,
			Duration:         int(time.Since(attemptStartedAt).Milliseconds()),
		}
		if err != nil {
			timedOut = timedOut || attemptTimedOut || errors.Is(err, context.DeadlineExceeded)
			attempt.Status = model.AttemptFailed
			attempt.Msg = truncateKeyTestError(err.Error())
			attempts = append(attempts, attempt)
			failures = append(failures, err.Error())
			if attemptTimedOut || errors.Is(err, context.DeadlineExceeded) {
				break
			}
			continue
		}
		attempt.Status = model.AttemptSuccess
		attempts = append(attempts, attempt)
		result.Success = true
		result.Protocol = protocol
		return result, attempts, false, marshalLoggedTestRequests(requestBodies), marshalLoggedTestResponses(responseBodies)
	}
	result.Error = truncateKeyTestError(strings.Join(failures, "; "))
	return result, attempts, timedOut, marshalLoggedTestRequests(requestBodies), marshalLoggedTestResponses(responseBodies)
}

type loggedTestRequest struct {
	Protocol string          `json:"protocol"`
	Body     json.RawMessage `json:"body"`
}

type loggedTestResponse struct {
	Protocol string `json:"protocol"`
	Body     string `json:"body"`
}

func marshalLoggedTestRequests(requests []loggedTestRequest) string {
	if len(requests) == 0 {
		return ""
	}
	if len(requests) == 1 {
		return string(requests[0].Body)
	}
	content, err := json.Marshal(requests)
	if err != nil {
		return ""
	}
	return string(content)
}

func marshalLoggedTestResponses(responses []loggedTestResponse) string {
	if len(responses) == 0 {
		return ""
	}
	content, err := json.Marshal(responses)
	if err != nil {
		return ""
	}
	return string(content)
}

// keyTestProtocolName 协议位在尝试备注里的可读名称, 供日志页区分同一模型试过的各个协议端点。
func keyTestProtocolName(protocol model.Protocol) string {
	switch protocol {
	case model.ProtocolAnthropicMessage:
		return "anthropic message"
	case model.ProtocolOpenAIResponse:
		return "openai responses"
	case model.ProtocolOpenAIChatCompletion:
		return "openai chat"
	case model.ProtocolTypeSafeSystemOne:
		return "typesafe systemone"
	default:
		return fmt.Sprintf("protocol %d", protocol)
	}
}

// keyTestLogFinalize 把单次测试的结果落成一条转发日志, 组装方式与 relayLogFinalize 同构。
// 每次测试一条, ID 走 RelayLogAdd 的同一雪花路径, 时间为秒级; tokens/cost 取自上游返回的
// usage(见 keyTestUsage), 用来回答"探测吃掉了多少额度"。填真值不会污染业务统计:
// 用量统计只由转发链路的 RequestState 写入, 测试日志只落 relay_logs, 不经过统计。
// clientName/userAgent 参数化测试来源: 渠道面板测试与分组成员测试由此在日志页区分。
// 渠道可能是尚未保存的表单渠道: 此时渠道主键取 0, 名称用表单名, 日志照写。
func keyTestLogFinalize(channel model.Channel, channelKey model.ChannelKey, modelName, errSummary, clientName, userAgent string, attempts []model.ChannelAttempt, requestContent, responseContent string, useTime int64, usage *keyTestUsage) {
	streaming := false
	status := StatusSuccess
	if errSummary != "" {
		status = StatusFailed
	}
	var protocol model.Protocol
	if len(attempts) > 0 {
		for _, candidate := range keyTestProtocols {
			if keyTestProtocolName(candidate) == attempts[len(attempts)-1].ChannelKeyRemark {
				protocol = candidate
				break
			}
		}
	}
	// 探测日志同样遵守 off 档: 不存正文就该一条都不存, 不能因为"探测体量小"留个例外。
	// 探测体本来就只有几 KB, 不需要增量切分。
	if op.RelayLogContentMode() == model.RelayLogContentModeOff {
		requestContent, responseContent = "", ""
	}
	relayLog := model.RelayLog{
		Time:              time.Now().Unix(),
		RequestModelName:  modelName,
		ActualModelName:   modelName,
		RequestAPIKeyName: channelKey.Name,
		ChannelId:         channel.ID,
		ChannelName:       channel.Name,
		UseTime:           int(useTime),
		Error:             errSummary,
		UserAgent:         userAgent,
		ClientName:        clientName,
		RequestContent:    requestContent,
		ResponseContent:   responseContent,
		Attempts:          attempts,
		TotalAttempts:     len(attempts),
		TargetProtocol:    protocol,
		Streaming:         &streaming,
		Status:            string(status),
	}
	if usage != nil {
		if metrics := usageMetrics(modelName, usage.llmUsage()); metrics.InputToken > 0 || metrics.OutputToken > 0 {
			relayLog.InputTokens = int(metrics.InputToken)
			relayLog.OutputTokens = int(metrics.OutputToken)
			relayLog.CachedTokens = int(metrics.CacheReadToken)
			relayLog.CacheCreationTokens = int(metrics.CacheWriteToken)
			relayLog.Cost = metrics.InputCost + metrics.OutputCost
		}
	}
	if err := op.RelayLogAdd(context.Background(), relayLog); err != nil {
		log.Warnf("failed to save key test log: %v", err)
	}
}

// TestGroupMembers 对分组全部成员逐个发起最小真实请求, 返回逐成员结果, 顺序与成员提交序一致。
// 每个成员按其授权的实际协议位试测(顺序与渠道 key 测试共用 keyTestProtocols), 任一协议成功即停
// 并清除该成员冷却; 不可用成员不发请求, 直接以原因记失败。成员间有界并发(信号量上限 4);
// ctx 取消时剩余成员不再发往上游, 已发出的按取消记失败, 与 TestChannelKey 的取消语义一致。
// 手动模式与正则分组同样适用: 成员可用性与选择模式无关, 手动模式无路由状态时清冷却为空操作。
func TestGroupMembers(ctx context.Context, group model.Group) []model.GroupMemberTestResult {
	results := make([]model.GroupMemberTestResult, len(group.Items))
	semaphore := make(chan struct{}, groupTestConcurrency)
	var waitGroup sync.WaitGroup
	for i, item := range group.Items {
		waitGroup.Add(1)
		go func(index int, item model.GroupItem) {
			defer waitGroup.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			// 各 goroutine 只写自己的下标, waitGroup.Wait 保证读取前全部写完; 空成员分组直接返回空切片。
			results[index] = testGroupMember(ctx, group, item)
		}(i, item)
	}
	waitGroup.Wait()
	return results
}

func TestGroupMembersStream(ctx context.Context, group model.Group, quick bool, onResult func(model.GroupMemberTestResult)) {
	semaphore := make(chan struct{}, groupTestConcurrency)
	channelSlots := make(map[int]chan struct{})
	for _, item := range group.Items {
		if channelSlots[item.ChannelID] == nil {
			channelSlots[item.ChannelID] = make(chan struct{}, 2)
		}
	}
	completed := make(chan model.GroupMemberTestResult, groupTestConcurrency)
	var waitGroup sync.WaitGroup
	for _, item := range group.Items {
		waitGroup.Add(1)
		go func(item model.GroupItem) {
			defer waitGroup.Done()
			select {
			case channelSlots[item.ChannelID] <- struct{}{}:
			case <-ctx.Done():
				completed <- testGroupMember(ctx, group, item)
				return
			}
			defer func() { <-channelSlots[item.ChannelID] }()
			select {
			case semaphore <- struct{}{}:
			case <-ctx.Done():
				completed <- testGroupMember(ctx, group, item)
				return
			}
			defer func() { <-semaphore }()
			result := testGroupMemberWithTimeout(ctx, group, item, keyTestTimeout)
			completed <- result
		}(item)
	}
	go func() {
		waitGroup.Wait()
		close(completed)
	}()
	for result := range completed {
		onResult(result)
	}
}

// testGroupMember 测试单个分组成员: 授权解析复用转发链路(ChannelGrantGet → ChannelGet),
// 解析失败的不可用成员不发请求, 以原因摘要记失败。测通的成员立即清除冷却;
// 每次真实发往上游的请求照写一条测试日志, 客户端标识用分组测试的固定值。
// TestGroupItem 测试单个分组成员, 供成员级定时调度使用: 一次只测一个成员,
// 并发与"同一渠道不同时打"由调用方控制 —— 组内并发那套是给人工整组测试用的。
func TestGroupItem(ctx context.Context, group model.Group, item model.GroupItem) model.GroupMemberTestResult {
	return testGroupMember(ctx, group, item)
}

func testGroupMember(ctx context.Context, group model.Group, item model.GroupItem) model.GroupMemberTestResult {
	return testGroupMemberWithTimeout(ctx, group, item, keyTestTimeout)
}

func testGroupMemberWithTimeout(ctx context.Context, group model.Group, item model.GroupItem, attemptTimeout time.Duration) model.GroupMemberTestResult {
	// 成员读取时补齐的展示字段先垫底: 授权解析失败时渠道三件套无从回查, 界面仍能对上行列。
	result := model.GroupMemberTestResult{
		ItemID:      item.ID,
		ChannelName: item.ChannelName,
		ModelName:   item.ModelName,
		KeyName:     item.KeyName,
		Status:      "unavailable",
	}
	grant, err := op.ChannelGrantGet(item.ChannelGrantID)
	if err != nil {
		result.Error = truncateKeyTestError(err.Error())
		return result
	}
	channel, err := op.ChannelGet(grant.ChannelModel.ChannelID)
	if err != nil {
		result.Error = truncateKeyTestError(err.Error())
		return result
	}
	channelModel := grant.ChannelModel
	channelKey := *grant.ChannelKey
	// 名称以解析到的实体为准, 与真实转发看到的渠道/模型/凭据一致。
	result.ChannelName = channel.Name
	result.ModelName = channelModel.Name
	result.KeyName = channelKey.Name
	if ctx.Err() != nil {
		// 请求还没发出就结束了: 客户端断开, 或本轮预算(分组级 10 分钟)已耗尽。
		// 两种都不代表上游状态, 一律记 canceled —— 探测结论侧会整条跳过它。
		// 曾经把 DeadlineExceeded 记成 timeout, 于是大组里排在后面的成员一次请求都没发,
		// 却背了一次失败计数, 连续几轮就足以被误判死。
		result.Error = ctx.Err().Error()
		result.Status = "canceled"
		clientName, userAgent := testClientNameOf(ctx)
		keyTestLogFinalize(channel, channelKey, channelModel.Name, result.Error, clientName, userAgent, nil, "", "", 0, nil)
		return result
	}

	startedAt := time.Now()
	// 协议位取该授权自身的位掩码: 授权位就是"模型 x 凭据"的实际协议位, 无需再按 grants 数组匹配。
	usage := &keyTestUsage{}
	keyResult, attempts, timedOut, requestContent, responseContent := testChannelKeyModelWithTimeout(ctx, channel, channelKey, channelModel.Name, protocolsOfMask(grant.Protocols), attemptTimeout, usage)
	result.Success = keyResult.Success
	result.Protocol = keyResult.Protocol
	result.Error = keyResult.Error
	result.UseTime = time.Since(startedAt).Milliseconds()
	result.Status = "failed"
	if timedOut {
		result.Status = "timeout"
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		result.Status = "canceled"
	}
	if result.Success {
		result.Status = "passed"
		result.CooldownCleared = clearMemberCooldown(group.ID, item.ID)
	}
	// 探测结果同样计入排序窗口: 没有流量的渠道只能靠探测积累表现。
	// unavailable 与 canceled 不算 —— 前者根本没发请求, 后者是请求被打断, 都不代表上游状态。
	if result.Status != "unavailable" && result.Status != "canceled" {
		RecordGrantOutcome(item.ChannelGrantID, !result.Success)
	}
	clientName, userAgent := testClientNameOf(ctx)
	keyTestLogFinalize(channel, channelKey, channelModel.Name, result.Error, clientName, userAgent, attempts, requestContent, responseContent, result.UseTime, usage)
	return result
}

// sendKeyTestRequest 按指定协议构最小非流式请求并发往上游, 2xx 且响应可按该协议解析才算连通。
// 请求体经出站转换器生成(与转发链路同构), 渠道的参数覆盖与自定义 Header 同样生效;
// 代理选择与转发同源, 由此测到的路径才是真实转发会走的路径。
func sendKeyTestRequest(ctx context.Context, channel model.Channel, outbound transformer.Outbound, modelName string, usage *keyTestUsage) ([]byte, []byte, error) {
	effort := keyTestReasoningEffort
	if _, rejected := probeReasoningRejected.Load(channel.ID); rejected {
		effort = ""
	}
	requestBody, responseBody, err := sendProbeOnce(ctx, channel, outbound, modelName, usage, effort)
	if err == nil || effort == "" || !probeRejectedReasoning(err) {
		return requestBody, responseBody, err
	}
	// 这个渠道不认关思考参数: 记下来, 立刻按原样(不带该参数)重发一次。
	// 只记不抛错 —— 探测的目标是判断通不通, 少省一点额度远不如给出正确结论要紧。
	probeReasoningRejected.Store(channel.ID, struct{}{})
	log.Debugf("channel %d rejects reasoning_effort=%s, probing without it: %v", channel.ID, keyTestReasoningEffort, err)
	return sendProbeOnce(ctx, channel, outbound, modelName, usage, "")
}

// probeRejectedReasoning 判断这次失败是不是"不认关思考参数"造成的:
// 只有 4xx 且报文里点名 reasoning/thinking 才算, 别的 400(比如参数越界)照常按失败处理。
func probeRejectedReasoning(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	if !strings.Contains(message, "400") && !strings.Contains(message, "422") {
		return false
	}
	for _, keyword := range []string{"reasoning", "thinking", "unsupported parameter", "unknown parameter", "unrecognized"} {
		if strings.Contains(message, keyword) {
			return true
		}
	}
	return false
}

// sendProbeOnce 按给定思考等级发一次探测请求; effort 为空表示不带该参数。
func sendProbeOnce(ctx context.Context, channel model.Channel, outbound transformer.Outbound, modelName string, usage *keyTestUsage, effort string) ([]byte, []byte, error) {
	probeText := "1+1等于几？"
	maxTokens := keyTestMaxTokens
	llmRequest := &llm.Request{
		Model:           modelName,
		Messages:        []llm.Message{{Role: "user", Content: llm.MessageContent{Content: &probeText}}},
		MaxTokens:       &maxTokens,
		ReasoningEffort: effort,
	}
	// System One 只认决策体: 用一条最小决策请求代替对话探测, 判活口径不变(2xx 且响应可解析)。
	if outbound.APIFormat() == llm.APIFormatTypeSafeSystemOne {
		llmRequest = &llm.Request{
			Model:       modelName,
			RequestType: llm.RequestTypeSystemOne,
			SystemOne: &llm.SystemOneRequest{
				State:     map[string]any{"probe": "octopus key test"},
				Questions: map[string]llm.SystemOneQuestion{"probe": {Type: "noul", Instructions: "返回这条请求是否可达的判断"}},
			},
		}
	}
	request, err := outbound.TransformRequest(ctx, llmRequest)
	if err != nil {
		return nil, nil, err
	}
	if err := applyChannelConfig(channel, request); err != nil {
		return nil, nil, err
	}
	requestBody := append([]byte(nil), request.Body...)

	ctx, cancel := context.WithTimeout(ctx, keyTestTimeout)
	defer cancel()

	httpClient, closeIdle, err := resolveUpstreamClient(channel)
	if err != nil {
		return requestBody, nil, err
	}
	if closeIdle != nil {
		defer closeIdle()
	}

	response, err := httpclient.NewHttpClientWithClient(httpClient).Do(ctx, request)
	if err != nil {
		var failure *httpclient.Error
		if errors.As(err, &failure) {
			// 上游错误原文最有诊断价值, 状态行带正文一并返回, 汇总层统一截断。
			return requestBody, truncateLogBody(failure.Body), fmt.Errorf("upstream %s: %s", failure.Status, strings.TrimSpace(string(failure.Body)))
		}
		return requestBody, nil, err
	}
	responseBody := truncateLogBody(response.Body)
	// 2xx 之后仍解析一次: 确认响应是所选协议讲得通的形状, 空壳 200 不算连通。
	parsed, err := outbound.TransformResponse(ctx, response)
	if err != nil {
		return requestBody, responseBody, fmt.Errorf("unparsable response: %v: %s", err, strings.TrimSpace(string(response.Body)))
	}
	// 能解析出来才有可信用量; 报错响应(4xx/5xx)通常不带 usage, 上游也未必计费。
	usage.add(parsed.Usage)
	return requestBody, responseBody, nil
}

func truncateLogBody(body []byte) []byte {
	if len(body) <= keyTestMaxLogBodyLength {
		return append([]byte(nil), body...)
	}
	truncated := append([]byte(nil), body[:keyTestMaxLogBodyLength]...)
	return append(truncated, []byte("\n...[truncated]")...)
}

// truncateKeyTestError 把失败原因截断到上限以内, 与 probe 包的截断风格一致。
func truncateKeyTestError(message string) string {
	if len(message) <= keyTestMaxErrorLength {
		return message
	}
	return message[:keyTestMaxErrorLength]
}

// keyTestFormat 把协议位折成响应解析用的 APIFormat。
// 只有探测侧需要它(要按协议读响应正文判空), 转发链的 format 来自客户端请求本身。
func keyTestFormat(protocol model.Protocol) llm.APIFormat {
	switch protocol {
	case model.ProtocolAnthropicMessage:
		return llm.APIFormatAnthropicMessage
	case model.ProtocolOpenAIResponse:
		return llm.APIFormatOpenAIResponse
	case model.ProtocolTypeSafeSystemOne:
		return llm.APIFormatTypeSafeSystemOne
	default:
		return llm.APIFormatOpenAIChatCompletion
	}
}
