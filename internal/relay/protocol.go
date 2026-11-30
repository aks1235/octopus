package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/tidwall/gjson"
)

// buildPassthroughRequest 构造同协议透传的上游请求: 目标地址, 认证和请求体由渠道决定, 客户端的其余请求头和查询参数
// 经 MergeInboundRequest 透传给上游, 其中认证类, 库自管类和逐跳类请求头会被丢弃以免覆盖渠道凭据。
// 地址与认证取自出站转换器对一个占位请求的转换结果, 使透传与跨协议转换共用同一套地址拼接, 避免两处规则分歧;
// openai 与 anthropic 出站转换器会校验模型名非空, 故占位请求必须带本轮真实的上游模型名。
func buildPassthroughRequest(format llm.APIFormat, raw *httpclient.Request, channel model.Channel, outbound transformer.Outbound, modelName string) (*httpclient.Request, error) {
	probeText := "probe"
	probeRequest := &llm.Request{
		Model:    modelName,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: &probeText}}},
	}
	// System One 转换器只认决策体, 对话消息会被它判为缺参; 此处只为解析地址与认证, 探测体不会发往上游。
	if format == llm.APIFormatTypeSafeSystemOne {
		probeRequest.RequestType = llm.RequestTypeSystemOne
		probeRequest.SystemOne = &llm.SystemOneRequest{
			State:     map[string]any{"probe": true},
			Questions: map[string]llm.SystemOneQuestion{"probe": {Type: "noul", Instructions: "probe"}},
		}
	}
	probe, err := outbound.TransformRequest(context.Background(), probeRequest)
	if err != nil {
		return nil, fmt.Errorf("resolve upstream endpoint: %w", err)
	}

	// Content-Type 属于库自管头, 不会随客户端请求透传, 需按客户端原值显式重建。
	contentType := raw.Headers.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}

	request := httpclient.MergeInboundRequest(&httpclient.Request{
		Method:    raw.Method,
		URL:       probe.URL,
		Headers:   http.Header{"Content-Type": []string{contentType}},
		Body:      raw.Body,
		Auth:      probe.Auth,
		APIFormat: format.String(),
	}, raw)
	// 新库把 User-Agent 列入合并屏蔽头(避免客户端 UA 覆盖出站转换器要求的 UA), 客户端 UA
	// 不再随 MergeInboundRequest 透传, 需按客户端原值显式重建; 置于 applyChannelConfig 之前,
	// 渠道自定义 Header 里的 UA 仍可覆盖它。
	if userAgent := raw.Headers.Get("User-Agent"); userAgent != "" {
		request.Headers.Set("User-Agent", userAgent)
	}
	request, err = httpclient.FinalizeAuthHeaders(request)
	if err != nil {
		return nil, err
	}
	if err := applyChannelConfig(channel, request); err != nil {
		return nil, err
	}
	return request, nil
}

// streamEventParse 是一次流事件解析的全部结论, 供流式循环按事件一次取用:
// 结束判定与错误、输出相位、本次增量正文与思考增量的字符数。
// 其中 last/err/phase 与既有的 inspectStreamEvent/streamEventPhase 语义一一对应。
type streamEventParse struct {
	last        bool   // 该事件是否结束了整个响应流: 为 true 时转发循环立即 break。
	completed   bool   // 上游业务终态是否已到达, 但仍需继续读取流转发剩余事件。
	err         error  // 该事件本身导致的失败, 非 nil 时本轮不可提交。
	phase       string // 该事件归属的输出相位, 空串表示不改变既有相位。
	textLen     int    // 该事件携带的正文增量字符数, 思考增量与其它事件为零。
	thinkingLen int    // 该事件携带的思考增量字符数, 正文增量与其它事件为零; 用于思考相位的实时速度 (R1)。
}

// parseStreamEvent 按客户端协议单次解析一个流事件, 同时得出结束判定, 输出相位与增量字符数。
// 每事件只解析一次 (R4): 相位分类, 实时速度的字符量与结束判定搭车同一份解析, 不为其中任何一项新增解析。
// 思考增量与正文增量分列两个字段: 思考期计思考相位速度、正文期计输出相位速度 (R1), 两者不混。
// 事件此时已按客户端协议编码(同协议透传的原样, 跨协议转换后亦为客户端格式), 故一律按客户端协议分类;
// 本函数不 panic, 供流式循环直接调用。
func parseStreamEvent(format llm.APIFormat, event *httpclient.StreamEvent) streamEventParse {
	if event == nil || len(event.Data) == 0 {
		return streamEventParse{}
	}

	switch format {
	case llm.APIFormatOpenAIChatCompletion:
		if bytes.Equal(event.Data, llm.DoneStreamEvent.Data) {
			return streamEventParse{last: true}
		}
		// 一次解析同时覆盖错误判定(顶层的 error 字段)与相位和正文增量(choices[0].delta)。
		var chunk chatStreamChunk
		if err := json.Unmarshal(event.Data, &chunk); err != nil {
			return chatChunkFallback(event)
		}
		if event.Type == "error" || chunk.Error.Message != "" || chunk.Error.Type != "" || chunk.Error.Code != "" {
			detail := chunk.Error
			if detail.Message == "" {
				detail.Message = "openai stream error"
			}
			return streamEventParse{last: true, err: &llm.ResponseError{Detail: detail}}
		}
		// 业务终态与协议流结束分离 (R1): OpenAI Chat 在 finish_reason 之后仍有 usage 分片与 [DONE],
		// 故此处只标记业务已收尾、不结束转发, 否则会丢掉用量 (R4)。
		// 判定须早于下方 delta 检查: 部分上游的终态分片不带 delta 字段。
		// 空串防御不可省: FinishReason 是 *string, 有上游(如 Sensenova)在每一个流分片里下发
		// finish_reason:"", 不防空串会把每一片都误判成业务终态。
		if len(chunk.Choices) > 0 && chunk.Choices[0].FinishReason != nil && *chunk.Choices[0].FinishReason != "" {
			return streamEventParse{completed: true}
		}
		if len(chunk.Choices) == 0 || chunk.Choices[0].Delta == nil {
			return streamEventParse{}
		}
		delta := chunk.Choices[0].Delta
		if delta.ReasoningContent != nil && *delta.ReasoningContent != "" {
			return streamEventParse{phase: phaseThinking, thinkingLen: textCharCount(*delta.ReasoningContent)}
		}
		if delta.Content.Content != nil && *delta.Content.Content != "" {
			return streamEventParse{phase: phaseAnswering, textLen: textCharCount(*delta.Content.Content)}
		}
		return streamEventParse{}

	case llm.APIFormatOpenAIResponse:
		var parsed responses.StreamEvent
		if err := json.Unmarshal(event.Data, &parsed); err != nil {
			return streamEventParse{last: true, err: fmt.Errorf("decode responses stream event: %w", err)}
		}
		switch parsed.Type {
		case responses.StreamEventTypeResponseCompleted:
			// 已完成事件仍可能携带非 completed 的终态, 需按 status 与 error 区分成败。
			if parsed.Response == nil || parsed.Response.Status == nil || *parsed.Response.Status == "" || *parsed.Response.Status == "completed" {
				return streamEventParse{last: true}
			}
			if parsed.Response.Error != nil {
				return streamEventParse{last: true, err: &llm.ResponseError{Detail: llm.ErrorDetail{Code: parsed.Response.Error.Code, Message: parsed.Response.Error.Message, Type: parsed.Response.Error.Type}}}
			}
			return streamEventParse{last: true, err: &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response " + *parsed.Response.Status, Type: "response_" + *parsed.Response.Status}}}
		case responses.StreamEventTypeResponseFailed:
			if parsed.Response != nil && parsed.Response.Error != nil {
				return streamEventParse{last: true, err: &llm.ResponseError{Detail: llm.ErrorDetail{Code: parsed.Response.Error.Code, Message: parsed.Response.Error.Message, Type: parsed.Response.Error.Type}}}
			}
			return streamEventParse{last: true, err: &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response failed", Type: "response_failed"}}}
		case responses.StreamEventTypeResponseIncomplete:
			message := "response incomplete"
			if parsed.Response != nil && parsed.Response.IncompleteDetails != nil && parsed.Response.IncompleteDetails.Reason != "" {
				message += ": " + parsed.Response.IncompleteDetails.Reason
			}
			return streamEventParse{last: true, err: &llm.ResponseError{Detail: llm.ErrorDetail{Message: message, Type: "response_incomplete"}}}
		case responses.StreamEventTypeResponseCancelled:
			return streamEventParse{last: true, err: &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response cancelled", Type: "response_cancelled"}}}
		case responses.StreamEventTypeError:
			if parsed.Message == "" {
				parsed.Message = "responses stream error"
			}
			return streamEventParse{last: true, err: &llm.ResponseError{Detail: llm.ErrorDetail{Code: parsed.Code, Message: parsed.Message, Type: "stream_error"}}}
		case responses.StreamEventTypeReasoningSummaryTextDelta, responses.StreamEventTypeReasoningTextDelta:
			return streamEventParse{phase: phaseThinking, thinkingLen: textCharCount(parsed.Delta)}
		case responses.StreamEventTypeOutputTextDelta:
			return streamEventParse{phase: phaseAnswering, textLen: textCharCount(parsed.Delta)}
		default:
			return streamEventParse{}
		}

	case llm.APIFormatAnthropicMessage:
		var parsed anthropic.StreamEvent
		if err := json.Unmarshal(event.Data, &parsed); err != nil {
			return streamEventParse{last: true, err: fmt.Errorf("decode anthropic stream event: %w", err)}
		}
		if parsed.Type == "" {
			return streamEventParse{last: true, err: errors.New("anthropic stream event type is empty")}
		}
		// SSE 事件名与正文类型不一致说明流已错乱, 不能继续按协议解析。
		if event.Type != "" && event.Type != parsed.Type {
			return streamEventParse{last: true, err: fmt.Errorf("anthropic stream event type mismatch: %s != %s", event.Type, parsed.Type)}
		}
		if parsed.Type == "message_stop" {
			return streamEventParse{last: true}
		}
		if parsed.Type == "error" {
			var failure anthropic.AnthropicError
			if err := json.Unmarshal(event.Data, &failure); err != nil {
				return streamEventParse{last: true, err: fmt.Errorf("decode anthropic stream error: %w", err)}
			}
			if failure.Error.Message == "" {
				failure.Error.Message = "anthropic stream error"
			}
			return streamEventParse{last: true, err: &llm.ResponseError{Detail: llm.ErrorDetail{Message: failure.Error.Message, Type: failure.Error.Type, RequestID: failure.RequestID}}}
		}
		// 相位与正文增量: 只有 content_block_delta 的 thinking/text 增量参与分类。
		if parsed.Type != "content_block_delta" || parsed.Delta == nil || parsed.Delta.Type == nil {
			return streamEventParse{}
		}
		switch *parsed.Delta.Type {
		case "thinking_delta":
			thinkingLen := 0
			if parsed.Delta.Thinking != nil {
				thinkingLen = textCharCount(*parsed.Delta.Thinking)
			}
			return streamEventParse{phase: phaseThinking, thinkingLen: thinkingLen}
		case "text_delta":
			textLen := 0
			if parsed.Delta.Text != nil {
				textLen = textCharCount(*parsed.Delta.Text)
			}
			return streamEventParse{phase: phaseAnswering, textLen: textLen}
		default:
			return streamEventParse{}
		}

	default:
		return streamEventParse{}
	}
}

// textCharCount 返回一段增量正文的字符数; 按字符(而非字节)计, 使跨语言文本的实时速度同量级可比。
func textCharCount(text string) int {
	return utf8.RuneCountInString(text)
}

// chatStreamChunk 是聊天流事件的单次解析落点: choices 提供相位与正文增量, 顶层 error 提供结束判定。
// 顶层 error 直接落在 llm.ErrorDetail 上, 与合并前 inspectStreamEvent 所用的 openai.OpenAIError 同形(该结构的
// Detail 亦以 "error" 为键), 故以事件下发的错误的识别口径保持不变; 不能改用 openai.Response.Error, 它的
// Detail 还多一层 "error" 嵌套, 与协议实际下发的 {"error":{...}} 不合。
type chatStreamChunk struct {
	Choices []openai.Choice `json:"choices"`
	Error   llm.ErrorDetail `json:"error"`
}

// chatChunkFallback 处理无法按分片结构解析的聊天事件(JSON 本身合法但某字段类型异常):
// 相位与字符量无从取得, 该分片按不改变相位、不累计字符量处理, 与合并前相位分类失败的表现一致;
// 结束判定沿用合并前的口径 —— 只有 JSON 语法错误或顶层 error 才终止流, 避免把畸形分片误判为流终止。
func chatChunkFallback(event *httpclient.StreamEvent) streamEventParse {
	var failure openai.OpenAIError
	if err := json.Unmarshal(event.Data, &failure); err != nil {
		return streamEventParse{last: true, err: fmt.Errorf("decode openai stream event: %w", err)}
	}
	if event.Type != "error" && failure.Detail.Message == "" && failure.Detail.Type == "" && failure.Detail.Code == "" {
		return streamEventParse{}
	}
	if failure.Detail.Message == "" {
		failure.Detail.Message = "openai stream error"
	}
	return streamEventParse{last: true, err: &llm.ResponseError{Detail: failure.Detail}}
}

// inspectStreamEvent 判断一个客户端协议流事件是否结束了整个响应流, 并识别以事件形式下发的上游错误。
// 返回 true 表示流已结束; 返回的 error 非空表示该事件本身即失败, 本轮不可提交。
// 它是 parseStreamEvent 结束判定视角的薄封装, 供上游预读使用, 语义与合并前完全一致。
func inspectStreamEvent(format llm.APIFormat, event *httpclient.StreamEvent) (bool, error) {
	parsed := parseStreamEvent(format, event)
	return parsed.last, parsed.err
}

// streamEventPhase 判断一个流事件所处相位: thinking 表示模型正在思考(reasoning 增量), answering 表示模型正在输出正文。
// 解析失败、非增量事件或未知协议返回空串, 调用方据此保持相位不变。
// 它是 parseStreamEvent 相位视角的薄封装, 常规事件与合并前的相位分类逐项一致; 仅在下列两类自相矛盾的分片上不同,
// 且都不改变结束判定与写给客户端的内容: ① 分片既带顶层 error 或事件名 error、又带增量 —— 合并前仍会分类相位,
// 现在按失败事件处理不再分类(该轮随即失败, 相位已无意义); ② 分片带类型异常的无关字段(如 usage/created 非对象)
// —— 合并前的相位分类会因整体解码失败而丢相位, 现在只看 choices/delta 反而能正常分类。
func streamEventPhase(format llm.APIFormat, event *httpclient.StreamEvent) string {
	return parseStreamEvent(format, event).phase
}

// emptyAnswerMessage 是"上游只返回思考、没有正文"的统一失败原因, 尝试明细与请求终态共用,
// 便于在日志里按这个串检索这类失败。
const emptyAnswerMessage = "upstream returned empty answer (reasoning-only stop)"

// emptyAnswerReason 判断一份完整响应是否为"只有思考、没有正文"的空回答; 返回空串表示不算空回答。
// 背景: 部分推理模型在上游以 finish_reason=stop 正常结束时, 只输出 reasoning_content 而没有 content
// (社区称 reasoning-only stop)。若当成功提交, 客户端会拿到空白回复且不会重试, 因此按本轮失败处理,
// 由既有失败路径换成员重试。绝不把思考内容冒充正文: 那会让客户端以为已经答完, 连重试机会都没有。
// 以下四种情况不算空回答:
//   - 任一候选带非空正文 (多候选时只要一个可用即视为可用);
//   - 出现工具调用 (正文本就为空, 内容在 tool_calls / tool_use / function_call 里);
//   - 命中长度或过滤器上限 (客户端 max_tokens 太小、或内容被上游过滤, 属客户端配置与内容策略问题);
//   - 拒答 (refusal 非空, 是合法回答)。
//
// 结构无法识别、或本身是错误响应时返回空串: 本函数只负责识别空回答, 不改动既有的错误判定口径。
// emptyAnswerReason 是转发链的口径: 命中输出上限 / 内容过滤 / 未完成时**不算**失败——
// 客户端要了长输出被截断是正常服务语义, 判失败会错误地换成员重试。
func emptyAnswerReason(format llm.APIFormat, body []byte) string {
	return emptyAnswerReasonWith(format, body, true)
}

// emptyAnswerReasonWith 是空正文判定的唯一实现, tolerateTruncation 决定"被上限截断算不算答出"。
//
// 转发链传 true(见 emptyAnswerReason); 探测传 false: 探测问的是"这个成员能不能给出答案",
// 命中 8192 上限却连一个字都没吐, 说明它在思考里空转——对探测而言这就是答不出, 不能标成可用
// (2026-11-10 实测: max_tokens 偏小时思考模型会返回 content 为空 + finish_reason=length 的 200)。
func emptyAnswerReasonWith(format llm.APIFormat, body []byte, tolerateTruncation bool) string {
	if len(body) == 0 {
		return "upstream returned empty response body"
	}
	// 错误响应由既有错误判定处理, 不在这里重复归类。
	if gjson.GetBytes(body, "error").Exists() {
		return ""
	}

	switch format {
	case llm.APIFormatTypeSafeSystemOne:
		// 决策响应以 answers 承载结论; answers 为空说明模型没有给出任何判断, 与空正文同义。
		if len(gjson.GetBytes(body, "answers").Map()) == 0 {
			return emptyAnswerMessage
		}
		return ""

	case llm.APIFormatAnthropicMessage:
		root := gjson.GetBytes(body, "content")
		if !root.Exists() {
			return ""
		}
		hasText, hasTool := false, false
		for _, block := range root.Array() {
			switch block.Get("type").String() {
			case "text":
				if strings.TrimSpace(block.Get("text").String()) != "" {
					hasText = true
				}
			case "tool_use", "server_tool_use":
				hasTool = true
			}
		}
		switch gjson.GetBytes(body, "stop_reason").String() {
		case "max_tokens":
			if tolerateTruncation {
				return ""
			}
		case "refusal":
			// 拒答是模型的真实回应, 两种口径下都不算空正文。
			return ""
		}
		if hasText || hasTool {
			return ""
		}
		return emptyAnswerMessage

	case llm.APIFormatOpenAIResponse:
		root := gjson.GetBytes(body, "output")
		if !root.Exists() {
			return ""
		}
		hasText, hasTool := false, false
		for _, item := range root.Array() {
			itemType := item.Get("type").String()
			if itemType == "message" {
				for _, part := range item.Get("content").Array() {
					partType := part.Get("type").String()
					if (partType == "output_text" || partType == "text") && strings.TrimSpace(part.Get("text").String()) != "" {
						hasText = true
					}
				}
				continue
			}
			// reasoning 是思考项而非工具调用; 其余非 message 项 (function_call / web_search_call 等) 都算工具调用。
			if itemType != "" && itemType != "reasoning" {
				hasTool = true
			}
		}
		// incomplete 涵盖命中输出上限与内容过滤两类终态: 转发链容忍(截断是正常语义), 探测不容忍。
		if hasText || hasTool || (tolerateTruncation && gjson.GetBytes(body, "status").String() == "incomplete") {
			return ""
		}
		return emptyAnswerMessage

	default:
		choices := gjson.GetBytes(body, "choices").Array()
		if len(choices) == 0 {
			return ""
		}
		hasText, hasTool, hasRefusal, limited := false, false, false, false
		for _, choice := range choices {
			message := choice.Get("message")
			// content 通常是字符串, 少数上游以分片数组下发, 数组形态要逐片取 text, 否则会被误判为空正文。
			switch content := message.Get("content"); {
			case content.IsArray():
				for _, part := range content.Array() {
					if strings.TrimSpace(part.Get("text").String()) != "" {
						hasText = true
					}
				}
			case strings.TrimSpace(content.String()) != "":
				hasText = true
			}
			if calls := message.Get("tool_calls"); calls.Exists() && len(calls.Array()) > 0 {
				hasTool = true
			}
			if message.Get("refusal").String() != "" {
				hasRefusal = true
			}
			switch choice.Get("finish_reason").String() {
			case "length", "max_tokens", "content_filter":
				limited = true
			}
		}
		if hasText || hasTool || hasRefusal || (tolerateTruncation && limited) {
			return ""
		}
		return emptyAnswerMessage
	}
}

// validateResponse 检查统一响应中需要在提交前判定为失败的终止原因; 仅 Responses 协议会以正常响应下发这类终态。
func validateResponse(format llm.APIFormat, response *llm.Response) error {
	if response == nil {
		return errors.New("upstream response is empty")
	}
	if format != llm.APIFormatOpenAIResponse || len(response.Choices) == 0 || response.Choices[0].FinishReason == nil {
		return nil
	}
	switch *response.Choices[0].FinishReason {
	case "error":
		return &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response failed", Type: "response_failed"}}
	case "length":
		return &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response incomplete", Type: "response_incomplete"}}
	case "cancelled":
		return &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response cancelled", Type: "response_cancelled"}}
	default:
		return nil
	}
}
