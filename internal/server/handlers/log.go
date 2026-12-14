package handlers

import (
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/relay"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/gin-contrib/sse"
	"github.com/gin-gonic/gin"
)

func init() {
	router.NewGroupRouter("/api/v1/log").
		Use(middleware.Auth()).
		AddRoute(
			router.NewRoute("/overview/stream", http.MethodGet).
				Handle(streamOverview),
		).
		AddRoute(
			router.NewRoute("/list", http.MethodGet).
				Handle(listLog),
		).
		AddRoute(
			router.NewRoute("/channel-attempts", http.MethodGet).
				Handle(channelAttempts),
		).
		AddRoute(
			router.NewRoute("/history/clear", http.MethodDelete).
				Handle(clearHistory),
		).
		AddRoute(
			router.NewRoute("/:id/request-body", http.MethodGet).
				Handle(getRequestBody),
		).
		AddRoute(
			router.NewRoute("/:id/response-body", http.MethodGet).
				Handle(getResponseBody),
		).
		AddRoute(
			router.NewRoute("/:id/session", http.MethodGet).
				Handle(getLogSession),
		).
		AddRoute(
			router.NewRoute("/:id", http.MethodGet).
				Handle(getLogDetail),
		).
		AddRoute(
			router.NewRoute("/:request_id/:round/stop", http.MethodPost).
				Handle(interruptRound),
		).
		AddRoute(
			router.NewRoute("/clear", http.MethodDelete).
				Handle(clearLog),
		)
}

// listLog 分页查询历史转发日志, 支持时间区间、错误过滤与 API Key/模型名多选筛选。
func listLog(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "50"))
	startTimeStr := c.Query("start_time")
	endTimeStr := c.Query("end_time")
	hasError := c.Query("has_error") == "true"
	apiKeyNamesStr := c.Query("api_key_names")
	var apiKeyNames []string
	if apiKeyNamesStr != "" {
		apiKeyNames = strings.Split(apiKeyNamesStr, ",")
	}
	modelNamesStr := c.Query("model_names")
	var modelNames []string
	if modelNamesStr != "" {
		modelNames = strings.Split(modelNamesStr, ",")
	}
	// 来源: 默认只看真实转发。探测(面板测试/分组测试/定时探测)噪声大, 要看得显式切过去;
	// 未知取值按"不限来源"处理, 前端拼错不至于把列表打空。
	source := c.DefaultQuery("source", model.RelayLogSourceRelay)
	switch source {
	case model.RelayLogSourceRelay, model.RelayLogSourceProbe:
	default:
		source = ""
	}
	channelNamesStr := c.Query("channel_names")
	var channelNames []string
	if channelNamesStr != "" {
		channelNames = strings.Split(channelNamesStr, ",")
	}
	// 关键词在请求/响应正文里模糊匹配; 首尾空白没有意义, 先裁掉。
	keyword := strings.TrimSpace(c.Query("keyword"))

	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 50
	}

	var startTime, endTime *int
	if startTimeStr != "" && endTimeStr != "" {
		st, err := strconv.Atoi(startTimeStr)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
		et, err := strconv.Atoi(endTimeStr)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
		startTime = &st
		endTime = &et
	}

	logs, err := op.RelayLogList(c.Request.Context(), startTime, endTime, page, pageSize, hasError, apiKeyNames, modelNames, source, channelNames, keyword)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}

	resp.Success(c, logs)
}

// channelAttemptsResponse 按渠道查调用明细的响应体。
type channelAttemptsResponse struct {
	List      []model.ChannelAttemptDetail `json:"list"`
	Total     int                          `json:"total"`
	Truncated bool                         `json:"truncated"` // 恒 false: attempts 规范化后分页走索引、结果不再截断(字段保留以维持前端契约)
}

// channelAttempts 按渠道返回其保留期内的每次调用明细(查规范化表 relay_log_attempts),只读。
func channelAttempts(c *gin.Context) {
	channelIDStr := c.Query("channel_id")
	if channelIDStr == "" {
		resp.Error(c, http.StatusBadRequest, "missing channel_id")
		return
	}
	channelID, err := strconv.Atoi(channelIDStr)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid channel_id")
		return
	}

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "50"))

	list, total, truncated, err := op.RelayLogAttemptsByChannel(c.Request.Context(), channelID, page, pageSize)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	if list == nil {
		// 返回非 null 的空数组,前端解构更稳
		list = []model.ChannelAttemptDetail{}
	}

	resp.Success(c, channelAttemptsResponse{
		List:      list,
		Total:     total,
		Truncated: truncated,
	})
}

// clearHistory 清空持久化的历史日志(内存缓冲与数据库一并清空)。
// 与 /clear(清进程内请求状态)是两个入口, 语义互不覆盖。
func clearHistory(c *gin.Context) {
	if err := op.RelayLogClear(c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

// getLogDetail 按需加载单条日志的完整详情(含请求/响应内容与 attempts)。
func getLogDetail(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid log id")
		return
	}

	logDetail, err := op.RelayLogGet(c.Request.Context(), id)
	if err != nil {
		resp.Error(c, http.StatusNotFound, "log not found")
		return
	}

	resp.Success(c, logDetail)
}

// getLogSession 返回同会话中不晚于该条的最近若干条日志摘要。
//
// 用途: delta 档只存"本轮新增", 前序内容要靠同一会话更早的那些日志还原,
// 详情弹窗据此列出可点开的"前几轮"。只回时间/模型/用量等轻量字段, 正文仍按需单条拉取。
// 会话指纹为空(非 chat 请求)时返回空数组, 前端据此不显示入口。
func getLogSession(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid log id")
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))

	list, err := op.RelayLogSessionPrev(c.Request.Context(), id, limit)
	if err != nil {
		// 与 getLogDetail 同一口径: 取不到就当这条日志不存在。
		resp.Error(c, http.StatusNotFound, "log not found")
		return
	}
	if list == nil {
		// 返回非 null 的空数组, 前端解构更稳。
		list = []op.RelayLogSessionEntry{}
	}

	resp.Success(c, list)
}

// interruptRound 中止请求当前轮次匹配的上游调用。
func interruptRound(c *gin.Context) {
	requestID, err := strconv.ParseUint(c.Param("request_id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request id")
		return
	}
	round, err := strconv.Atoi(c.Param("round"))
	if err != nil || round < 1 {
		resp.Error(c, http.StatusBadRequest, "invalid round")
		return
	}
	relay.Interrupt(requestID, round)
	c.Status(http.StatusNoContent)
}

// clearLog 删除全部已完成的请求记录，并在释放记录引用后主动执行垃圾回收。
func clearLog(c *gin.Context) {
	relay.Clear()
	runtime.GC()
	c.Status(http.StatusNoContent)
}

// getRequestBody 返回指定请求的原始请求体。
func getRequestBody(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request id")
		return
	}
	resp.Success(c, relay.RequestBody(id))
}

// getResponseBody 返回指定请求当前保存的响应体。
func getResponseBody(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request id")
		return
	}
	resp.Success(c, relay.ResponseBody(id))
}

// streamOverview 逐条发送建立连接时的概览及后续请求更新。
func streamOverview(c *gin.Context) {
	prepareSSE(c)
	snapshot, updates := relay.OpenRequestStream()
	defer relay.CloseRequestStream(updates)
	if len(snapshot) == 0 {
		// Flush a real SSE comment so proxies forward the empty-state response immediately.
		if _, err := c.Writer.Write([]byte(": connected\n\n")); err != nil {
			return
		}
		c.Writer.Flush()
	}
	for _, request := range snapshot {
		if err := sse.Encode(c.Writer, sse.Event{Event: "log", Data: request}); err != nil {
			return
		}
		c.Writer.Flush()
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := c.Writer.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			c.Writer.Flush()
		case request, ok := <-updates:
			if !ok {
				return
			}
			if err := sse.Encode(c.Writer, sse.Event{Event: "log", Data: request}); err != nil {
				return
			}
			c.Writer.Flush()
		}
	}
}

// prepareSSE 设置实时日志连接需要的响应头。
func prepareSSE(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
}
