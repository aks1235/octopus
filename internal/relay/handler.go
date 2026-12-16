package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/charmbracelet/log"
	"github.com/gin-contrib/sse"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/looplj/axonhub/llm/transformer/typesafe"
	"github.com/tidwall/sjson"
)

// Forward 按客户端协议承载一个请求的完整转发过程: 解析请求, 定位分组, 循环选目标请求上游, 直至提交响应或请求结束。
func Forward(format llm.APIFormat) gin.HandlerFunc {
	// 客户端协议同时定出入站转换器和请求协议位: 后者随请求状态推给界面, 也是每轮选择上游协议的首选。
	var inbound transformer.Inbound
	requestProtocol := model.ProtocolOpenAIChatCompletion
	switch format {
	case llm.APIFormatOpenAIResponse:
		inbound = responses.NewInboundTransformer()
		requestProtocol = model.ProtocolOpenAIResponse
	case llm.APIFormatAnthropicMessage:
		inbound = anthropic.NewInboundTransformer()
		requestProtocol = model.ProtocolAnthropicMessage
	case llm.APIFormatTypeSafeSystemOne:
		inbound = typesafe.NewSystemOneInboundTransformer()
		requestProtocol = model.ProtocolTypeSafeSystemOne
	default:
		inbound = openai.NewInboundTransformer()
	}

	return func(c *gin.Context) {
		// 完整读取客户端请求, 正文先登记到请求状态, 后续每轮直接改写为当前目标请求。
		raw, err := httpclient.ReadHTTPRequest(c.Request)
		if err != nil {
			rejectRequest(c, inbound, err)
			return
		}

		// 此处只读取选组和分流所需字段; 完整协议校验由同协议上游或跨协议 pipeline 完成。
		var metadata struct {
			Model     string `json:"model"`  // 客户端请求的分组名称。
			Streaming bool   `json:"stream"` // 客户端是否请求流式响应。
		}
		if err := json.Unmarshal(raw.Body, &metadata); err != nil {
			rejectRequest(c, inbound, err)
			return
		}

		// System One 没有流式响应: 客户端误带 stream 标记时按非流式处理, 并把该字段从请求体剔除,
		// 免得上游按流式校验后拒收。
		if requestProtocol == model.ProtocolTypeSafeSystemOne && metadata.Streaming {
			metadata.Streaming = false
			if body, err := sjson.DeleteBytes(raw.Body, "stream"); err == nil {
				raw.Body = body
				if len(raw.JSONBody) > 0 {
					raw.JSONBody = slices.Clone(body)
				}
			}
		}

		// API Key 限定了模型范围时只放行范围内的模型, 为空表示不限制。
		if allowed, ok := c.Get("supported_models"); ok {
			if names, _ := allowed.([]string); len(names) > 0 && !slices.Contains(names, metadata.Model) {
				rejectRequest(c, inbound, errors.New("model not supported by this api key"))
				return
			}
		}

		// 客户端请求的模型名称即分组名称; 分组不存在说明模型名错误, 等待也不会出现该分组。
		// 分组主键随请求状态一并登记, 界面由此可直接按主键取分组而不必按名称回查。
		group, err := op.GroupGetByName(metadata.Model)
		if err != nil {
			rejectRequest(c, inbound, errors.New("model not found"))
			return
		}
		// 分组存在但没有可用成员(与界面卡片「可用 X/Y」同口径, 计数为 0)时按同样方式立刻拒绝:
		// 与 /v1/models 的隐藏口径一致, 客户端拿不到模型名也不会挂起等待到超时。
		// 请求进行中成员才被停用的仍走下方循环的既有等待语义, 此处只拦入口。
		if op.GroupHealthyMemberCount(group) == 0 {
			rejectRequest(c, inbound, errors.New("model not found"))
			return
		}

		// 登记进程内请求状态, 返回的记录是后续全部状态写入和前端可视化推送的入口。
		// 客户端识别与思考等级在创建时一次定稿: 两值全轮不变, 状态流与落库日志共用。
		apiKeyID := c.GetInt("api_key_id")
		userAgent := c.Request.UserAgent()
		reasoningEffort := extractReasoningEffort(format, raw.Body)
		ctx := c.Request.Context()
		request := newRequestState(ctx, metadata.Model, group.ID, requestProtocol, metadata.Streaming, string(raw.Body), apiKeyID, userAgent, reasoningEffort)
		failedItemID := 0    // 当前累计连续失败次数的成员 ID。
		failures := 0        // 该成员包含首次请求的连续失败次数。
		walk := &routeWalk{} // 本请求的选路游标: 失败后从当前成员向下继续并绕圈, 不回队头重扫。

		// 转发日志的采集与落库: attempts 记录每轮实际发起的上游尝试(等待型轮次不记),
		// 终态出函数时统一组装落库。闭包捕获变量本身, 终值即为全量。
		var attempts []model.ChannelAttempt
		// 本请求已计入排序窗口的授权: 同一请求对同一渠道只记一格, 重试不重复记账。
		recordedGrants := make(map[int]struct{}, 4)
		var firstValidAt time.Time // 首次取得可提交响应的时刻, 作为日志的首字时间。
		defer func() {
			relayLogFinalize(request, metadata.Model, attempts, apiKeyID, userAgent, reasoningEffort, firstValidAt)
		}()

		for {
			if ctx.Err() != nil {
				request.markCanceled(ctx.Err(), "", nil)
				return
			}

			// 分组配置和成员随时可改, 故每轮重新读取; 分组被删除时等待它重新出现。
			group, err = op.GroupGetByName(metadata.Model)
			if err != nil {
				if !request.wait(ctx, model.DefaultGroupRelayConfig().MemberRetryIntervalSeconds) {
					return
				}
				continue
			}

			// 手动模式取人工指定的成员, 故障转移与轮询模式按游标选择未禁用且不在冷却中的成员。
			// 没有目标时等待重新选择, 期间人工切换渠道, 补齐成员或成员冷却到期即可让请求继续。
			item := pickGroupItem(group, walk, requestProtocol)
			if item.ID == 0 {
				if !request.wait(ctx, group.RelayConfig.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			// 登记游标: 下一轮从本轮成员继续(粘住重试或向下切换), 不回队头。
			walk.lastItemID = item.ID

			// 成员指向的授权缺失, 渠道或凭据被停用, 或两侧已被删除时等待, 该成员可能很快被改回可用配置。
			// 选路已在 pickGroupItem 剔除不可选成员, 此处校验仅兜底同轮内的变更; ChannelGrantGet 一次校验齐这几种情况。
			// 成员若在选出后恰好占用恢复探测, 此处归还名额, 免得禁用期间其他冷却到期的成员无从探测。
			grant, err := op.ChannelGrantGet(item.ChannelGrantID)
			if err != nil {
				releaseRouteProbe(group, item.ID)
				if !request.wait(ctx, group.RelayConfig.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			channelModel := grant.ChannelModel
			channelKey := grant.ChannelKey

			// 成员指向的渠道已被删除时同样等待, 该成员可能很快被改回可用渠道。
			channel, err := op.ChannelGet(channelModel.ChannelID)
			if err != nil {
				releaseRouteProbe(group, item.ID)
				if !request.wait(ctx, group.RelayConfig.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}

			// 将分组成员配置的真实模型写入本轮上游请求。
			raw.Body, err = sjson.SetBytes(raw.Body, "model", channelModel.Name)
			if err != nil {
				request.markFailed(err, "", nil)
				rejectRequest(c, inbound, err)
				return
			}
			// OpenAI Chat 流式响应需显式要求上游在末尾附带用量。
			if metadata.Streaming && format == llm.APIFormatOpenAIChatCompletion {
				raw.Body, err = sjson.SetBytes(raw.Body, "stream_options.include_usage", true)
				if err != nil {
					request.markFailed(err, "", nil)
					rejectRequest(c, inbound, err)
					return
				}
			}

			// 在渠道授权支持的协议内选出本轮上游协议, 按该协议的路径与授权绑定的凭据构造出站转换器。
			// 先于登记本轮目标: 选中的协议是本轮目标的一部分, 需与渠道和模型一并推给界面。
			outbound, targetProtocol, passthrough, err := buildOutbound(channel, grant, *channelKey, requestProtocol)

			// 为本轮上游调用建立独立取消入口并登记当前目标; 取消原因用于区分人工中止与响应超时。
			roundCtx, cancelRoundCause := context.WithCancelCause(ctx)
			// 人工中止和本轮完成都使用普通 canceled 原因, 超时回调则写入具体的超时错误。
			cancelRound := func() {
				cancelRoundCause(context.Canceled)
			}
			request.startRound(cancelRound, channel.Name, channelModel.Name, targetProtocol)

			roundStartedAt := time.Now() // 本轮上游调用的开始时间, 用于统计首个有效响应耗时。

			// 请求上游并等待首个有效响应: 非流式等待完整响应, 流式等待首个事件。
			// 同协议渠道原样直通, 跨协议渠道经转换后请求; 此时尚未写给客户端, 失败仍可换目标重试。
			var result *upstreamResponse
			if err == nil {
				timeoutSeconds := group.RelayConfig.MemberNonStreamResponseTimeoutSeconds // 非流式等待完整响应, 流式分支改为首事件超时。
				timeoutErr := errors.New("upstream non-stream response timeout")          // 具体错误用于区分超时与人工中止。
				if metadata.Streaming {
					timeoutSeconds = group.RelayConfig.MemberStreamFirstEventTimeoutSeconds
					timeoutErr = errors.New("upstream stream first event timeout")
				}
				// 计时器取消本轮上下文, 让正在等待 HTTP 响应或首个流事件的调用及时返回。
				timeoutTimer := time.AfterFunc(time.Duration(timeoutSeconds)*time.Second, func() {
					cancelRoundCause(timeoutErr)
				})
				// 客户端与渠道协议一致时直接透传, 其余组合通过 pipeline 转换。
				if passthrough {
					result, err = sendPassthrough(roundCtx, format, raw, channel, outbound, metadata.Streaming, channelModel.Name)
				} else {
					result, err = sendConverted(roundCtx, format, raw, channel, outbound, metadata.Streaming)
				}
				// 上游调用返回即结束首响应等待; Stop 失败说明已到期, 主动取消可避免等待异步回调完成。
				if !timeoutTimer.Stop() {
					cancelRoundCause(timeoutErr)
				}
				if context.Cause(roundCtx) == timeoutErr {
					err = timeoutErr
					// 超时与响应返回同时发生时舍弃尚未提交的流结果, 避免把超时误记为成功。
					if result != nil && result.events != nil {
						result.events.Close()
						if result.closeIdle != nil {
							result.closeIdle()
						}
					}
				}
			}

			// reasoning-only stop 兜底: 完整响应里既没有正文也没有工具调用时, 按本轮失败走既有失败路径,
			// 换下一个成员重试。绝不把思考内容冒充正文 —— 那会让客户端以为已经答完, 连重试都没有。
			emptyAnswer := false
			if err == nil && !metadata.Streaming && result != nil {
				if reason := emptyAnswerReason(format, result.body); reason != "" {
					err = errors.New(reason)
					emptyAnswer = true
				}
			}

			if err != nil {
				// 记录本轮上游调用已经结束及其失败原因。
				request.finishRound(err.Error())
				// 父上下文结束说明客户端已经取消, 归还探测占用并以取消终态结束请求。
				if ctx.Err() != nil {
					roundEndedAt := time.Now()
					// 本轮是否已经取得可提交响应: 已吐过内容的轮次被断开属于客户端行为, 不归因渠道。
					gotContent := !firstValidAt.IsZero() && firstValidAt.After(roundStartedAt)
					// 是否记渠道失败由"本轮有没有吐过内容"决定, 不再单看耗时:
					// 已经输出后被断开是客户端行为, 一个字节都没给才可能是上游没响应。
					if clientCancelCountsAgainstChannel(roundStartedAt, firstValidAt, roundEndedAt) {
						recordOutcomeOnce(recordedGrants, item.ChannelGrantID, true)
					}
					// 取消轮也落一条 attempt: 调用详情页按 attempts 展开, 不记这一条就看不到本次取消,
					// 与排序窗口的记账对不上; 日志的渠道字段同样取自 attempts, 缺它会让渠道显示为空。
					cancelReason := "客户端在本轮无响应时断开"
					if gotContent {
						cancelReason = "客户端在输出过程中断开"
					}
					canceledAttempt := model.ChannelAttempt{
						ChannelID:        channel.ID,
						ChannelKeyID:     channelKey.ID,
						ChannelName:      channel.Name,
						ChannelKeyRemark: channelKey.Name,
						ModelName:        channelModel.Name,
						AttemptNum:       len(attempts) + 1,
						Status:           model.AttemptCanceled,
						Duration:         int(roundEndedAt.Sub(roundStartedAt).Milliseconds()),
						Msg:              cancelReason,
					}
					attempts = append(attempts, canceledAttempt)
					request.appendAttempt(canceledAttempt)
					releaseRouteProbe(group, item.ID)
					request.markCanceled(ctx.Err(), "", nil)
					return
				}
				failedAttempt := model.ChannelAttempt{
					ChannelID:        channel.ID,
					ChannelKeyID:     channelKey.ID,
					ChannelName:      channel.Name,
					ChannelKeyRemark: channelKey.Name,
					ModelName:        channelModel.Name,
					AttemptNum:       len(attempts) + 1,
					Status:           model.AttemptFailed,
					Duration:         int(time.Since(roundStartedAt).Milliseconds()),
					Msg:              err.Error(),
				}
				attempts = append(attempts, failedAttempt)
				// 同步进实时状态: 失败当场就能在界面上看到, 而不是等请求结束才随日志落库。
				request.appendAttempt(failedAttempt)
				// 只有能指向渠道的失败才计入排序窗口; 400/404 这类请求本身的问题不计, 否则整组一起背锅。
				if channelOutcomeCountable(err, emptyAnswer) {
					recordOutcomeOnce(recordedGrants, item.ChannelGrantID, true)
				}
				// 仅人工中止本轮时不计失败也不等待; 响应超时属于真实失败并消耗尝试次数。
				if context.Cause(roundCtx) == context.Canceled {
					releaseRouteProbe(group, item.ID)
					continue
				}
				cancelRound()
				// 本轮真实失败只计入当前渠道和成员, 客户端取消与人工中止不计为渠道故障。
				metrics := model.StatsMetrics{WaitTime: time.Since(roundStartedAt).Milliseconds(), RequestFailed: 1}
				_ = op.ChannelStatsUpdate(channel.ID, metrics)
				_ = op.ChannelModelStatsUpdate(channelModel.ID, metrics)
				_ = op.ChannelKeyStatsUpdate(channelKey.ID, metrics)

				// 成员改变时重新开始累计该成员在本请求内的连续失败次数。
				if failedItemID == item.ID {
					failures++
				} else {
					failedItemID = item.ID
					failures = 1
				}
				// 达到总尝试次数时成员进入冷却并立即重新选路, 否则等待后重试。
				// 空正文是"成员给出了完整但不可用的回答", 与传输类故障不同: 立即冷却, 不再消耗剩余尝试次数,
				// 避免为同一段不可用响应重复付出整段生成耗时。
				coolFailures := failures
				if emptyAnswer {
					coolFailures = group.RelayConfig.MemberMaxAttempts
				}
				if recordRouteFailure(group, item.ID, coolFailures) {
					continue
				}
				if !request.wait(ctx, group.RelayConfig.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			// 记录本轮已经取得可提交的上游响应。
			request.finishRound("")
			roundWaitTime := time.Since(roundStartedAt).Milliseconds() // 流式响应只统计等待首帧的时间。
			// 首字只对流式请求有意义: 非流式走到这里时整个正文已经到手, 此刻并非"首个 token 到达",
			// 记为 ftut 会正好等于总耗时, 让界面「生成窗口 = 总耗时 − 首字」塌成 0 而把速率虚高上千倍。
			if metadata.Streaming && firstValidAt.IsZero() {
				firstValidAt = time.Now()
				// 首个有效响应到达即记录首字耗时, 供界面与转发日志的 ftut 用同一数值推导输出速度。
				request.markFirstToken(firstValidAt)
			}
			successAttempt := model.ChannelAttempt{
				ChannelID:        channel.ID,
				ChannelKeyID:     channelKey.ID,
				ChannelName:      channel.Name,
				ChannelKeyRemark: channelKey.Name,
				ModelName:        channelModel.Name,
				AttemptNum:       len(attempts) + 1,
				Status:           model.AttemptSuccess,
				Duration:         int(roundWaitTime),
			}
			attempts = append(attempts, successAttempt)
			request.appendAttempt(successAttempt)
			// 上游成功后解除该成员的冷却与探测占用, 并按路由配置开始亲和。
			recordRouteSuccess(group, item.ID)
			// 记一次正面表现: 排序据此把稳定的成员往前放。
			recordOutcomeOnce(recordedGrants, item.ChannelGrantID, false)
			// 同协议透传时原样返回上游响应头; 跨协议响应没有需要透传的响应头。
			for key, values := range result.header {
				c.Writer.Header()[key] = values
			}

			// 非流式响应已经完整取得, 提交后一次写给客户端。
			if !metadata.Streaming {
				cancelRound()
				if c.Writer.Header().Get("Content-Type") == "" {
					c.Header("Content-Type", "application/json")
				}
				// 非流式响应已有完整用量, 本轮渠道和成员统计可在提交前一次完成。
				metrics := usageMetrics(channelModel.Name, result.usage)
				metrics.WaitTime = roundWaitTime
				metrics.RequestSuccess = 1
				metrics.DurationSum = roundWaitTime // 非流式响应已完整取得, 本轮等待即总耗时。
				metrics.DurationCount = 1
				if roundWaitTime > 0 && metrics.OutputToken > 0 {
					metrics.SpeedDurationSum = roundWaitTime
					metrics.SpeedOutputToken = metrics.OutputToken
				}
				_ = op.ChannelStatsUpdate(channel.ID, metrics)
				_ = op.ChannelModelStatsUpdate(channelModel.ID, metrics)
				_ = op.ChannelKeyStatsUpdate(channelKey.ID, metrics)
				request.markCommitted()
				n, err := c.Writer.Write(result.body)
				if err == nil && n != len(result.body) {
					err = io.ErrShortWrite
				}
				if err != nil {
					if ctx.Err() != nil {
						request.markCanceled(ctx.Err(), string(result.body), result.usage)
					} else {
						request.markFailed(err, string(result.body), result.usage)
					}
					return
				}
				request.markSucceeded(string(result.body), result.usage)
				return
			}

			// 首帧提交后仍需逐个事件判断协议终态: 上游发出结束事件后未必立即关闭响应体, 继续读取会一直阻塞到
			// 客户端断开, 从而把已完整交付的响应误判为 context canceled。
			if c.Writer.Header().Get("Content-Type") == "" {
				c.Header("Content-Type", "text/event-stream")
			}
			var encoded bytes.Buffer
			var chunks []*httpclient.StreamEvent
			event := result.first
			committed := false
			last := false      // 当前事件是否已按客户端协议结束整个响应流, 由下方单次解析给出。
			completed := false // 上游业务终态是否已到达 (R1): 决定收尾时的读取失败是否算真失败。
			for {
				if event != nil {
					// 每事件只解析一次 (R4): 结束判定, 相位与增量字符数搭车同一份解析。
					// 已提交的响应不能再换目标重试, 结束事件自身携带的失败原样转发给客户端, 并在转发后作为本请求终态。
					parsed := parseStreamEvent(format, event)
					last, err = parsed.last, parsed.err
					// 业务终态只记标记、不结束转发: OpenAI Chat 的 finish_reason 之后仍有 usage 分片需收取 (R4)。
					if parsed.completed {
						completed = true
					}
					// 相位与字符量搭车同一份解析入账 (R1): 相位变化时重计时并推送, 思考增量计思考相位速度、
					// 正文增量计输出相位速度; 相位未定或非增量事件不累计不发布。
					request.addPhaseChars(parsed.phase, parsed.textLen+parsed.thinkingLen)
					chunks = append(chunks, event)
					encoded.Reset()
					if encodeErr := sse.Encode(&encoded, sse.Event{Id: event.LastEventID, Event: event.Type, Data: event.Data}); encodeErr != nil {
						err = encodeErr
						break
					}
					if !committed {
						request.markCommitted()
						committed = true
					}
					n, writeErr := c.Writer.Write(encoded.Bytes())
					if writeErr == nil && n != encoded.Len() {
						writeErr = io.ErrShortWrite
					}
					if writeErr != nil {
						err = writeErr
						break
					}
					c.Writer.Flush()
				}
				if last {
					break
				}
				if !result.events.Next() {
					err = result.events.Err()
					// 业务已正常收尾 (R2): 尾部读取失败不再计为请求失败 —— 部分上游发完 finish_reason 后
					// 不发 [DONE] 也不干净关闭连接, 成败不应取决于 TCP 如何关闭。未见业务终态即中断仍按真中断报错 (R3)。
					if err != nil && completed {
						err = nil
					}
					break
				}
				event = result.events.Current()
			}
			result.events.Close()
			// 事件流已读完, 渠道专用代理的独占连接池到此归还。
			if result.closeIdle != nil {
				result.closeIdle()
			}
			cancelRound()
			// 使用客户端协议转换器聚合已转发事件, 统一取得最终响应正文和用量。
			responseBody, meta, aggregateErr := inbound.AggregateStreamChunks(context.WithoutCancel(ctx), chunks)
			if aggregateErr == nil {
				result.usage = meta.Usage
			}
			// reasoning-only stop 兜底: 上游以正常终态结束、流也已完整收下, 但聚合出的正文为空且没有工具调用。
			// 此时正文已经空着流给了客户端, 无法再换成员重试; 按本轮失败落账并把成员打入冷却,
			// 让后续请求自然避开它, 而不是把空回复当成功留在日志里。同样不伪造正文。
			// 判定只看"上游业务终态是否已到达"(completed), 不看 ctx: 客户端收完最后一个分片后立刻断开
			// 是常态, 那会让 ctx 提前取消, 但空回答已经完整发生, 仍然要按失败落账。
			emptyAnswerStream := false
			if err == nil && aggregateErr == nil && completed {
				if reason := emptyAnswerReason(format, responseBody); reason != "" {
					err = errors.New(reason)
					emptyAnswerStream = true
					if len(attempts) > 0 {
						last := &attempts[len(attempts)-1]
						last.Status = model.AttemptFailed
						last.Msg = reason
					}
					recordRouteFailure(group, item.ID, group.RelayConfig.MemberMaxAttempts)
				}
			}
			// 流式响应结束并聚合出用量后, 按最终结果完成本轮渠道和成员统计。
			// 客户端中途断开不属于渠道故障: 不计成功也不计失败, 只保留等待耗时。
			metrics := usageMetrics(channelModel.Name, result.usage)
			metrics.WaitTime = roundWaitTime
			// 空正文即使赶上客户端断开也要记失败, 否则渠道页的成功率会把这类问题隐藏掉。
			if err == nil {
				metrics.RequestSuccess = 1
				// 总耗时到流结束才算得出来; 首字只用本轮首帧等待, 非流式没有首字可言。
				durationMs := time.Since(roundStartedAt).Milliseconds()
				metrics.DurationSum = durationMs
				metrics.DurationCount = 1
				if durationMs > 0 && metrics.OutputToken > 0 {
					metrics.SpeedDurationSum = speedGenerationMs(durationMs, roundWaitTime, metadata.Streaming)
					metrics.SpeedOutputToken = metrics.OutputToken
				}
				if metadata.Streaming && roundWaitTime > 0 {
					metrics.FtutSum = roundWaitTime
					metrics.FtutCount = 1
				}
			} else if ctx.Err() == nil || emptyAnswerStream {
				metrics.RequestFailed = 1
			}
			_ = op.ChannelStatsUpdate(channel.ID, metrics)
			_ = op.ChannelModelStatsUpdate(channelModel.ID, metrics)
			_ = op.ChannelKeyStatsUpdate(channelKey.ID, metrics)
			if err != nil {
				// 空正文是渠道给出的完整结论: 即使客户端此刻已经断开, 也要按失败落账。
				// 记成 canceled 会让这类问题在日志与统计里彻底消失, 排序窗口也就永远学不到教训。
				if ctx.Err() != nil && !emptyAnswerStream {
					request.markCanceled(ctx.Err(), string(responseBody), result.usage)
				} else {
					request.markFailed(err, string(responseBody), result.usage)
				}
				return
			}
			request.markSucceeded(string(responseBody), result.usage)
			return
		}
	}
}

// relayLogFinalize 在请求终态后组装一条转发日志并落库。
// 上游请求状态(RequestState)只在内存保留最近若干条, 历史回溯与渠道调用明细依赖此处的持久化;
// 取消与失败的请求同样落库, 与 fork 语义一致(空 attempts 表示请求未真正发往任何上游)。
func relayLogFinalize(request *RequestState, requestModel string, attempts []model.ChannelAttempt, apiKeyID int, userAgent, reasoningEffort string, firstValidAt time.Time) {
	// 正文按 relay_log_content_mode 分档落库。agent loop 客户端每轮都重发完整历史,
	// 全量存等于按轮数平方膨胀(delta 档只留本轮新增, 前序靠同会话更早的日志还原)。
	// 这一档只在日志侧生效: 发往上游的请求体是 raw.Body, 与这里无关。
	contentMode := op.RelayLogContentMode()
	requestContent, contentKind, sessionFingerprint := op.RelayLogRequestContent(request.body, contentMode)
	responseContent := request.responseBody
	if contentMode == model.RelayLogContentModeOff {
		responseContent = ""
	}

	relayLog := model.RelayLog{
		Time:               request.StartedAt.Unix(),
		RequestModelName:   requestModel,
		Attempts:           attempts,
		TotalAttempts:      len(attempts),
		UseTime:            int(request.Duration.Milliseconds()),
		Error:              request.Error,
		UserAgent:          userAgent,
		ClientName:         detectClient(userAgent),
		ReasoningEffort:    reasoningEffort,
		Protocol:           request.Protocol,
		TargetProtocol:     request.TargetProtocol,
		Streaming:          &request.Streaming,
		Status:             string(request.Status),
		RequestContent:     requestContent,
		ResponseContent:    responseContent,
		ContentKind:        contentKind,
		SessionFingerprint: sessionFingerprint,
	}

	// 最终渠道取最后一次成功尝试, 无成功尝试时取最后一次尝试, 与 fork saveLog 语义一致。
	lastID, lastName, actualModel := 0, "", ""
	for _, a := range attempts {
		if a.Status == model.AttemptSuccess {
			lastID, lastName, actualModel = a.ChannelID, a.ChannelName, a.ModelName
		}
	}
	if lastID == 0 && len(attempts) > 0 {
		last := attempts[len(attempts)-1]
		lastID, lastName, actualModel = last.ChannelID, last.ChannelName, last.ModelName
	}
	if lastName == "" && lastID > 0 {
		lastName = fmt.Sprintf("channel_%d", lastID)
	}
	relayLog.ChannelId = lastID
	relayLog.ChannelName = lastName
	if actualModel == "" {
		actualModel = requestModel
	}
	relayLog.ActualModelName = actualModel

	if apiKeyID > 0 {
		if apiKey, err := op.APIKeyGet(apiKeyID, context.Background()); err == nil {
			relayLog.RequestAPIKeyName = apiKey.Name
		}
	}

	// 用量与费用取请求状态定稿值, 不重算; 缓存命中/写入拆自 PromptTokensDetails。
	usage := request.Usage
	relayLog.InputTokens = int(usage.PromptTokens)
	relayLog.OutputTokens = int(usage.CompletionTokens)
	relayLog.Cost = request.Cost
	if usage.PromptTokensDetails != nil {
		relayLog.CachedTokens = int(usage.PromptTokensDetails.CachedTokens)
		relayLog.CacheCreationTokens = int(usage.PromptTokensDetails.WriteCachedTokens)
	}

	// 首字时间为首次取得可提交响应的时刻, 多轮重试时含前面轮次的耗时, 与 fork 语义一致。
	// 与实时状态的首字字段共用同一算法, 保证历史面板与实时卡片的速度数值一致。
	// 仅流式请求写 ftut: 非流式没有"首字"可言(记录处已跳过, 此处再挡一次并覆盖直接调用本函数的路径),
	// ftut 恒为 0 时界面按"无首字"处理, 回退总耗时做速度分母。
	if !firstValidAt.IsZero() && request.Streaming {
		relayLog.Ftut = firstTokenElapsedMs(request.StartedAt, firstValidAt)
	}

	if err := op.RelayLogAdd(context.Background(), relayLog); err != nil {
		log.Warnf("failed to save relay log: %v", err)
	}
}

// rejectRequest 以客户端协议的错误格式返回请求级失败, 用于尚未登记状态因而无需定稿的请求。
func rejectRequest(c *gin.Context, inbound transformer.Inbound, err error) {
	response := inbound.TransformError(c.Request.Context(), &llm.ResponseError{
		StatusCode: http.StatusBadRequest,
		Detail:     llm.ErrorDetail{Message: err.Error(), Type: "invalid_request_error"},
	})
	c.Data(response.StatusCode, "application/json", response.Body)
	c.Abort()
}
