package relay

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/looplj/axonhub/llm"
)

// setupRelayLogTest 初始化数据库与缓存, relayLogFinalize 经 op.RelayLogAdd 落库, 断言直接查库。
func setupRelayLogTest(t *testing.T) {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "relay-log-test.db"), false); err != nil {
		t.Fatalf("InitDB() error = %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	if err := op.InitCache(); err != nil {
		t.Fatalf("InitCache() error = %v", err)
	}
	// 上一个测试滞留在内存缓冲的日志会随本次 flush 落进新库, 先清空保证逐库断言从零开始。
	if err := op.RelayLogClear(context.Background()); err != nil {
		t.Fatalf("clear relay log buffer: %v", err)
	}
}

// flushAndLoad 走生产 flush 路径把缓冲落库后取全部行, 断言基于真实持久化链路。
func flushAndLoad(t *testing.T) []model.RelayLog {
	t.Helper()
	op.RelayLogSaveDBTask()
	var logs []model.RelayLog
	if err := db.GetDB().Order("id").Find(&logs).Error; err != nil {
		t.Fatalf("load relay logs: %v", err)
	}
	return logs
}

// TestRelayLogFinalize_assemblesFromTerminalState 验证终态组装语义:
// 最终渠道取最后一次成功尝试、无成功取最后一次、token/cost 取请求状态定稿值、空 attempts 允许。
func TestRelayLogFinalize_assemblesFromTerminalState(t *testing.T) {
	setupRelayLogTest(t)

	attempts := []model.ChannelAttempt{
		{ChannelID: 1, ChannelName: "ch-a", ModelName: "m-a", AttemptNum: 1, Status: model.AttemptFailed, Msg: "timeout"},
		{ChannelID: 2, ChannelName: "ch-b", ModelName: "m-b", AttemptNum: 2, Status: model.AttemptSuccess},
	}
	request := &RequestState{
		ID:             1,
		Status:         StatusSuccess,
		StartedAt:      time.Now().Add(-2 * time.Second),
		Duration:       2 * time.Second,
		Model:          "grp-x",
		Protocol:       model.ProtocolOpenAIChatCompletion,
		TargetProtocol: model.ProtocolAnthropicMessage,
		Streaming:      true,
		Usage: llm.Usage{
			PromptTokens:     100,
			CompletionTokens: 50,
			PromptTokensDetails: &llm.PromptTokensDetails{
				CachedTokens:      20,
				WriteCachedTokens: 10,
			},
		},
		Cost:         0.125,
		body:         "RAW-REQUEST",
		responseBody: "RESP-BODY",
	}
	request.Error = ""

	firstValidAt := time.Now().Add(-1 * time.Second)

	relayLogFinalize(request, "grp-x", attempts, 0, "claude-code/1.0.6", "xhigh", firstValidAt)

	logs := flushAndLoad(t)
	if len(logs) != 1 {
		t.Fatalf("expected 1 persisted log, got %d", len(logs))
	}
	got := logs[0]
	if got.Protocol != model.ProtocolOpenAIChatCompletion || got.TargetProtocol != model.ProtocolAnthropicMessage || got.Streaming == nil || !*got.Streaming || got.Status != string(StatusSuccess) {
		t.Errorf("request metadata = %d/%d/%v/%q, want Chat/Message/true/success", got.Protocol, got.TargetProtocol, got.Streaming, got.Status)
	}

	if got.RequestModelName != "grp-x" {
		t.Errorf("request model = %q, want grp-x", got.RequestModelName)
	}
	// 最终渠道取最后一次成功尝试(ch-b/m-b), 而非最后一条记录。
	if got.ChannelId != 2 || got.ChannelName != "ch-b" || got.ActualModelName != "m-b" {
		t.Errorf("final channel = %d/%q/%q, want 2/ch-b/m-b", got.ChannelId, got.ChannelName, got.ActualModelName)
	}
	if got.TotalAttempts != 2 || len(got.Attempts) != 2 {
		t.Errorf("attempts = %d/%d, want 2/2", got.TotalAttempts, len(got.Attempts))
	}
	if got.InputTokens != 100 || got.OutputTokens != 50 {
		t.Errorf("tokens = %d/%d, want 100/50", got.InputTokens, got.OutputTokens)
	}
	if got.CachedTokens != 20 || got.CacheCreationTokens != 10 {
		t.Errorf("cached tokens = %d/%d, want 20/10", got.CachedTokens, got.CacheCreationTokens)
	}
	if got.Cost != 0.125 {
		t.Errorf("cost = %v, want 0.125", got.Cost)
	}
	if got.RequestContent != "RAW-REQUEST" || got.ResponseContent != "RESP-BODY" {
		t.Errorf("content = %q/%q, want RAW-REQUEST/RESP-BODY", got.RequestContent, got.ResponseContent)
	}
	if got.UserAgent != "claude-code/1.0.6" {
		t.Errorf("user agent = %q, want claude-code/1.0.6", got.UserAgent)
	}
	if got.ClientName != "claude-code" {
		t.Errorf("client name = %q, want claude-code", got.ClientName)
	}
	if got.ReasoningEffort != "xhigh" {
		t.Errorf("reasoning effort = %q, want xhigh", got.ReasoningEffort)
	}
	if got.Ftut <= 0 {
		t.Errorf("ftut = %d, want > 0", got.Ftut)
	}
	if got.UseTime < 1900 || got.UseTime > 2200 {
		t.Errorf("use time = %d ms, want ~2000", got.UseTime)
	}
}

// TestRelayLogFinalize_deltaStoresOnlyNewTurn 默认 delta 档下, 长上下文请求只落"本轮新增":
// 历史(user+assistant)被丢掉, 本轮的问题保留, 并记下会话指纹供详情页串前序。
func TestRelayLogFinalize_deltaStoresOnlyNewTurn(t *testing.T) {
	setupRelayLogTest(t)

	pad := strings.Repeat("历", 20000)
	body := fmt.Sprintf(`{"model":"grp-x","messages":[`+
		`{"role":"user","content":"%s"},`+
		`{"role":"assistant","content":"上一轮的回答"},`+
		`{"role":"user","content":"这轮的问题"}]}`, pad)

	request := &RequestState{
		ID:           4,
		Status:       StatusSuccess,
		StartedAt:    time.Now().Add(-time.Second),
		Duration:     time.Second,
		Model:        "grp-x",
		body:         body,
		responseBody: "RESP-BODY",
	}

	relayLogFinalize(request, "grp-x", nil, 0, "claude-code/1.0.6", "", time.Time{})

	logs := flushAndLoad(t)
	if len(logs) != 1 {
		t.Fatalf("expected 1 persisted log, got %d", len(logs))
	}
	got := logs[0]
	if got.ContentKind != model.RelayLogContentKindDelta {
		t.Fatalf("content kind = %q, want delta", got.ContentKind)
	}
	if got.SessionFingerprint == "" {
		t.Error("session fingerprint should be set for chat body")
	}
	if strings.Contains(got.RequestContent, pad[:30]) {
		t.Error("historical user message should be dropped from delta content")
	}
	if !strings.Contains(got.RequestContent, "这轮的问题") {
		t.Error("current turn message should be kept")
	}
	if got.ResponseContent != "RESP-BODY" {
		t.Errorf("response content = %q, want RESP-BODY", got.ResponseContent)
	}
}

// TestRelayLogFinalize_offDropsAllContent off 档只留元数据: 请求与响应正文都不落库。
func TestRelayLogFinalize_offDropsAllContent(t *testing.T) {
	setupRelayLogTest(t)
	if err := op.SettingSetString(model.SettingKeyRelayLogContentMode, model.RelayLogContentModeOff); err != nil {
		t.Fatalf("set content mode: %v", err)
	}

	request := &RequestState{
		ID:           5,
		Status:       StatusSuccess,
		StartedAt:    time.Now().Add(-time.Second),
		Duration:     time.Second,
		Model:        "grp-y",
		body:         `{"model":"grp-y","messages":[{"role":"user","content":"hi"}]}`,
		responseBody: "RESP-BODY",
	}

	relayLogFinalize(request, "grp-y", nil, 0, "", "", time.Time{})

	logs := flushAndLoad(t)
	if len(logs) != 1 {
		t.Fatalf("expected 1 persisted log, got %d", len(logs))
	}
	if logs[0].RequestContent != "" || logs[0].ResponseContent != "" {
		t.Fatalf("off mode content = %q/%q, want empty", logs[0].RequestContent, logs[0].ResponseContent)
	}
}

// TestRelayLogFinalize_allFailedFallsBackToLastAttempt 全部失败时最终渠道取最后一次尝试。
func TestRelayLogFinalize_allFailedFallsBackToLastAttempt(t *testing.T) {
	setupRelayLogTest(t)

	attempts := []model.ChannelAttempt{
		{ChannelID: 1, ChannelName: "ch-a", ModelName: "m-a", AttemptNum: 1, Status: model.AttemptFailed},
		{ChannelID: 2, ChannelName: "ch-b", ModelName: "m-b", AttemptNum: 2, Status: model.AttemptFailed},
	}
	request := &RequestState{
		ID:        2,
		Status:    StatusFailed,
		StartedAt: time.Now().Add(-time.Second),
		Duration:  time.Second,
		Model:     "grp-y",
	}
	request.Error = "all members failed"

	relayLogFinalize(request, "grp-y", attempts, 0, "", "", time.Time{})

	logs := flushAndLoad(t)
	if len(logs) != 1 {
		t.Fatalf("expected 1 persisted log, got %d", len(logs))
	}
	l := logs[0]
	if l.ChannelId != 2 || l.ChannelName != "ch-b" || l.ActualModelName != "m-b" {
		t.Errorf("fallback channel = %d/%q/%q, want 2/ch-b/m-b", l.ChannelId, l.ChannelName, l.ActualModelName)
	}
	if l.Error != "all members failed" {
		t.Errorf("error = %q", l.Error)
	}
	if l.Ftut != 0 {
		t.Errorf("ftut = %d, want 0 when no valid response", l.Ftut)
	}
}

// TestRelayLogFinalize_emptyAttemptsModelFallback 空 attempts(未发起任何上游调用)时
// 模型名回退为请求模型名, 渠道为零值。
func TestRelayLogFinalize_emptyAttemptsModelFallback(t *testing.T) {
	setupRelayLogTest(t)

	request := &RequestState{
		ID:        3,
		Status:    StatusCanceled,
		StartedAt: time.Now(),
		Model:     "grp-z",
	}
	request.Error = "context canceled"

	relayLogFinalize(request, "grp-z", nil, 0, "", "", time.Time{})

	logs := flushAndLoad(t)
	if len(logs) != 1 {
		t.Fatalf("expected 1 persisted log, got %d", len(logs))
	}
	l := logs[0]
	if l.ChannelId != 0 || l.ChannelName != "" {
		t.Errorf("channel = %d/%q, want zero", l.ChannelId, l.ChannelName)
	}
	if l.ActualModelName != "grp-z" {
		t.Errorf("actual model = %q, want fallback grp-z", l.ActualModelName)
	}
	if l.TotalAttempts != 0 {
		t.Errorf("total attempts = %d, want 0", l.TotalAttempts)
	}
}
