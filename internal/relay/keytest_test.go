package relay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

// keyTestChannel 构一个直连测试渠道, 路径取协议默认值, 与保存后的渠道形状一致。
func keyTestChannel(baseURL string) model.Channel {
	return model.Channel{ChannelConfig: model.ChannelConfig{
		Name:                     "test-channel",
		BaseURL:                  baseURL,
		OpenAIChatCompletionPath: "/v1/chat/completions",
		OpenAIResponsePath:       "/v1/responses",
		AnthropicMessagePath:     "/v1/messages",
	}}
}

// anthropicMessageBody 一个可被 anthropic 出站转换器解析的最小非流式响应。
func anthropicMessageBody() string {
	return `{"id":"msg_test","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"model":"m-test","stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
}

// chatCompletionBody 一个可被 openai 出站转换器解析的最小非流式响应。
func chatCompletionBody() string {
	return `{"id":"chatcmpl_test","object":"chat.completion","created":1,"model":"m-test","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
}

func TestProtocolsOfMask_usesFullProbePriority(t *testing.T) {
	protocols := protocolsOfMask(model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse | model.ProtocolAnthropicMessage)
	want := []model.Protocol{model.ProtocolOpenAIChatCompletion, model.ProtocolOpenAIResponse, model.ProtocolAnthropicMessage}
	if len(protocols) != len(want) {
		t.Fatalf("protocols = %v, want %v", protocols, want)
	}
	for index := range want {
		if protocols[index] != want[index] {
			t.Fatalf("protocols = %v, want %v", protocols, want)
		}
	}
}

// TestChannelKey_successViaAnthropic 验证 Chat 与 Responses 不可用时可由 Messages 请求成功,
// 且上游实际收到渠道凭据与本轮模型名, 生成上限压到 1 token。
func TestChannelKey_successViaAnthropic(t *testing.T) {
	setupRelayLogTest(t)
	const testKey = "sk-test-123"
	var gotAuth, gotModel string
	var gotMaxTokens json.Number
	var gotContent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		gotAuth = r.Header.Get("X-API-Key")
		var body struct {
			Model     string      `json:"model"`
			MaxTokens json.Number `json:"max_tokens"`
			Messages  []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode anthropic request body: %v", err)
		}
		gotModel, gotMaxTokens = body.Model, body.MaxTokens
		if len(body.Messages) > 0 {
			gotContent = body.Messages[0].Content
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicMessageBody()))
	}))
	defer server.Close()

	results := TestChannelKey(context.Background(), keyTestChannel(server.URL), testKey, "k-1", []string{"m-test"}, nil)

	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %+v", results)
	}
	result := results[0]
	if !result.Success || result.Protocol != model.ProtocolAnthropicMessage || result.Error != "" {
		t.Fatalf("result = %+v, want success via anthropic without error", result)
	}
	if gotAuth != testKey {
		t.Fatalf("upstream got key %q, want %q", gotAuth, testKey)
	}
	if gotModel != "m-test" {
		t.Fatalf("upstream got model %q, want m-test", gotModel)
	}
	if gotMaxTokens.String() != "8192" {
		t.Fatalf("upstream got max_tokens %s, want 8192", gotMaxTokens.String())
	}
	if gotContent != "1+1等于几？" {
		t.Fatalf("upstream got content %q, want 1+1等于几？", gotContent)
	}
}

// TestChannelKey_successViaChatProtocol 验证完整探测优先尝试 Chat Completions, 成功协议记为 Chat。
func TestChannelKey_successViaChatProtocol(t *testing.T) {
	setupRelayLogTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(chatCompletionBody()))
		default:
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		}
	}))
	defer server.Close()

	results := TestChannelKey(context.Background(), keyTestChannel(server.URL), "sk-test", "k-1", []string{"m-test"}, nil)

	if len(results) != 1 || !results[0].Success {
		t.Fatalf("results = %+v, want success via chat fallback", results)
	}
	if results[0].Protocol != model.ProtocolOpenAIChatCompletion {
		t.Fatalf("protocol = %d, want chat completion bit %d", results[0].Protocol, model.ProtocolOpenAIChatCompletion)
	}
}

// TestChannelKey_failureWithErrorSummary 验证坏凭据场景: 全协议失败时聚合各协议摘要,
// 错误带上上游状态与原文, 供界面直接展示。
func TestChannelKey_failureWithErrorSummary(t *testing.T) {
	setupRelayLogTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"invalid api key"}}`, http.StatusUnauthorized)
	}))
	defer server.Close()

	results := TestChannelKey(context.Background(), keyTestChannel(server.URL), "sk-bad", "k-1", []string{"m-test"}, nil)

	if len(results) != 1 || results[0].Success {
		t.Fatalf("results = %+v, want failure", results)
	}
	message := results[0].Error
	if !strings.Contains(message, "401") || !strings.Contains(message, "invalid api key") {
		t.Fatalf("error %q must contain upstream status and body", message)
	}
	if len(message) > keyTestMaxErrorLength {
		t.Fatalf("error length %d exceeds cap %d", len(message), keyTestMaxErrorLength)
	}
}

// TestChannelKey_unreachableBaseURL 验证坏地址场景: 连接不通按失败返回并带原因摘要。
func TestChannelKey_unreachableBaseURL(t *testing.T) {
	setupRelayLogTest(t)
	// 端口 1 几乎必然无监听, 连接立即被拒, 不触发 30 秒等待。
	results := TestChannelKey(context.Background(), keyTestChannel("http://127.0.0.1:1"), "sk-test", "k-1", []string{"m-test"}, nil)

	if len(results) != 1 || results[0].Success {
		t.Fatalf("results = %+v, want failure on unreachable upstream", results)
	}
	if results[0].Error == "" {
		t.Fatalf("failure must carry an error summary")
	}
}

// TestChannelKey_truncatesLongErrors 验证上游整页报错被截断到上限, 结果不随上游正文无界膨胀。
func TestChannelKey_truncatesLongErrors(t *testing.T) {
	setupRelayLogTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, strings.Repeat("x", 4096), http.StatusUnauthorized)
	}))
	defer server.Close()

	results := TestChannelKey(context.Background(), keyTestChannel(server.URL), "sk-test", "k-1", []string{"m-test"}, nil)

	if len(results) != 1 || results[0].Success {
		t.Fatalf("results = %+v, want failure", results)
	}
	if len(results[0].Error) > keyTestMaxErrorLength {
		t.Fatalf("error length %d exceeds cap %d", len(results[0].Error), keyTestMaxErrorLength)
	}
}

// TestChannelKey_serialPerModel 验证逐模型串行且结果顺序与提交一致, 多模型整测的返回可直接逐行展示。
func TestChannelKey_serialPerModel(t *testing.T) {
	setupRelayLogTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicMessageBody()))
	}))
	defer server.Close()

	results := TestChannelKey(context.Background(), keyTestChannel(server.URL), "sk-test", "k-1", []string{"m-a", "m-b", "m-c"}, nil)

	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %+v", results)
	}
	for i, name := range []string{"m-a", "m-b", "m-c"} {
		if results[i].ModelName != name || !results[i].Success {
			t.Fatalf("results[%d] = %+v, want %q success", i, results[i], name)
		}
	}
}

// TestChannelKey_grantProtocolsAreRespected 验证协议位精确化: 授权里"模型 x 凭据"只勾了 Chat 时,
// 只试 Chat 端点 —— Anthropic 端点即便可用也不被触碰(无授权时会因优先级抢先成功)。
func TestChannelKey_grantProtocolsAreRespected(t *testing.T) {
	setupRelayLogTest(t)
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/v1/messages":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(anthropicMessageBody()))
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(chatCompletionBody()))
		default:
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		}
	}))
	defer server.Close()

	grants := []model.ChannelGrantConfig{{ModelName: "m-test", KeyName: "k-1", Protocols: model.ProtocolOpenAIChatCompletion}}
	results := TestChannelKey(context.Background(), keyTestChannel(server.URL), "sk-test", "k-1", []string{"m-test"}, grants)

	if len(results) != 1 || !results[0].Success {
		t.Fatalf("results = %+v, want success via granted chat bit", results)
	}
	if results[0].Protocol != model.ProtocolOpenAIChatCompletion {
		t.Fatalf("protocol = %d, want chat completion bit %d", results[0].Protocol, model.ProtocolOpenAIChatCompletion)
	}
	if len(paths) != 1 || paths[0] != "/v1/chat/completions" {
		t.Fatalf("upstream paths = %v, want only /v1/chat/completions", paths)
	}
}

// TestChannelKey_fallsBackToAllProtocolsWithoutGrant 验证回退路径: 查不到匹配授权或授权位为 0 时
// 按全协议位试测(现行为), 前序端点失败后仍可由后序端点测通。
func TestChannelKey_fallsBackToAllProtocolsWithoutGrant(t *testing.T) {
	cases := map[string][]model.ChannelGrantConfig{
		"no grants":    nil,
		"zero bits":    {{ModelName: "m-test", KeyName: "k-1", Protocols: 0}},
		"unknown bits": {{ModelName: "m-test", KeyName: "k-1", Protocols: 1 << 0}},
		"other key":    {{ModelName: "m-test", KeyName: "k-other", Protocols: model.ProtocolAnthropicMessage}},
	}
	for name, grants := range cases {
		t.Run(name, func(t *testing.T) {
			setupRelayLogTest(t)
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				if r.URL.Path == "/v1/messages" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(anthropicMessageBody()))
					return
				}
				http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			}))
			defer server.Close()

			results := TestChannelKey(context.Background(), keyTestChannel(server.URL), "sk-test", "k-1", []string{"m-test"}, grants)

			if len(results) != 1 || !results[0].Success {
				t.Fatalf("results = %+v, want fallback success via chat", results)
			}
			if results[0].Protocol != model.ProtocolAnthropicMessage {
				t.Fatalf("protocol = %d, want Anthropic message bit %d", results[0].Protocol, model.ProtocolAnthropicMessage)
			}
			wantPaths := []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"}
			if len(paths) != len(wantPaths) {
				t.Fatalf("upstream paths = %v, want %v", paths, wantPaths)
			}
			for index := range wantPaths {
				if paths[index] != wantPaths[index] {
					t.Fatalf("upstream paths = %v, want %v", paths, wantPaths)
				}
			}
		})
	}
}

// TestChannelKey_writesRelayLogPerModel 验证逐模型落测试日志: 成功与失败各一条,
// 客户端标识固定"面板测试", 凭据名/渠道/模型齐备, attempts 记录实际试过的协议端点。
func TestChannelKey_writesRelayLogPerModel(t *testing.T) {
	setupRelayLogTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
			http.Error(w, `{"error":"bad body"}`, http.StatusBadRequest)
			return
		}
		if body.Model == "m-bad" {
			http.Error(w, `{"error":{"message":"invalid api key"}}`, http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/v1/messages" {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicMessageBody()))
	}))
	defer server.Close()

	channel := model.Channel{ID: 7, ChannelConfig: keyTestChannel(server.URL).ChannelConfig}
	channel.Name = "log-channel"
	TestChannelKey(context.Background(), channel, "sk-test", "k-main", []string{"m-ok", "m-bad"}, nil)

	logs := flushAndLoad(t)
	if len(logs) != 2 {
		t.Fatalf("expected 2 persisted logs, got %d", len(logs))
	}
	byModel := make(map[string]model.RelayLog, len(logs))
	for _, entry := range logs {
		byModel[entry.RequestModelName] = entry
	}

	okLog, hasOk := byModel["m-ok"]
	if !hasOk {
		t.Fatalf("missing log for m-ok, got models %v", logs)
	}
	if okLog.ClientName != keyTestClientName || okLog.UserAgent != keyTestUserAgent {
		t.Errorf("client = %q/%q, want %q/%q", okLog.ClientName, okLog.UserAgent, keyTestClientName, keyTestUserAgent)
	}
	if okLog.RequestAPIKeyName != "k-main" {
		t.Errorf("request api key name = %q, want k-main", okLog.RequestAPIKeyName)
	}
	if okLog.ChannelId != 7 || okLog.ChannelName != "log-channel" {
		t.Errorf("channel = %d/%q, want 7/log-channel", okLog.ChannelId, okLog.ChannelName)
	}
	if okLog.ActualModelName != "m-ok" || okLog.Error != "" {
		t.Errorf("actual model/error = %q/%q, want m-ok/empty", okLog.ActualModelName, okLog.Error)
	}
	if !strings.Contains(okLog.RequestContent, "1+1等于几？") || !strings.Contains(okLog.RequestContent, `"max_tokens":8192`) || !strings.Contains(okLog.RequestContent, "anthropic message") {
		t.Errorf("request content = %q, want actual test body including prompt, token limit, and protocol", okLog.RequestContent)
	}
	if !strings.Contains(okLog.ResponseContent, "anthropic message") || !strings.Contains(okLog.ResponseContent, "msg_test") {
		t.Errorf("response content = %q, want actual upstream response and protocol", okLog.ResponseContent)
	}
	if okLog.TotalAttempts != 3 || len(okLog.Attempts) != 3 || okLog.Attempts[2].Status != model.AttemptSuccess {
		t.Errorf("attempts = %+v, want Chat and Responses failures followed by Messages success", okLog.Attempts)
	}
	if okLog.Streaming == nil || *okLog.Streaming || okLog.TargetProtocol != model.ProtocolAnthropicMessage || okLog.Status != string(StatusSuccess) {
		t.Errorf("test metadata = %v/%d/%q, want false/Message/success", okLog.Streaming, okLog.TargetProtocol, okLog.Status)
	}
	if okLog.Attempts[2].ChannelKeyRemark != "anthropic message" {
		t.Errorf("attempt remark = %q, want anthropic message", okLog.Attempts[2].ChannelKeyRemark)
	}
	// 探测记账: 用量取上游返回的 usage(前两个协议 4xx 不带 usage, 成功那次是 1/1),
	// 用于回答"探测吃掉多少额度"; 费用取决于价目表里有没有该模型, 故只断言非负。
	if okLog.InputTokens != 1 || okLog.OutputTokens != 1 {
		t.Errorf("tokens = %d/%d, want 1/1 from upstream usage", okLog.InputTokens, okLog.OutputTokens)
	}
	if okLog.Cost < 0 {
		t.Errorf("cost = %v, want non-negative", okLog.Cost)
	}
	if okLog.ID == 0 || okLog.Time == 0 {
		t.Errorf("id/time = %d/%d, want assigned snowflake id and unix time", okLog.ID, okLog.Time)
	}

	badLog, hasBad := byModel["m-bad"]
	if !hasBad {
		t.Fatalf("missing log for m-bad, got models %v", logs)
	}
	if badLog.Error == "" || !strings.Contains(badLog.Error, "401") {
		t.Errorf("error = %q, want summary containing 401", badLog.Error)
	}
	// 无匹配授权回退全协议位: 四个端点(含 System One 决策端点)各记一条失败尝试。
	if badLog.TotalAttempts != 4 || len(badLog.Attempts) != 4 {
		t.Fatalf("attempts = %d/%d, want 4/4", badLog.TotalAttempts, len(badLog.Attempts))
	}
	for _, attempt := range badLog.Attempts {
		if attempt.Status != model.AttemptFailed || attempt.Msg == "" {
			t.Errorf("attempt = %+v, want failed with message", attempt)
		}
	}
	if badLog.ChannelId != 7 || badLog.RequestAPIKeyName != "k-main" || badLog.ActualModelName != "m-bad" {
		t.Errorf("log fields = %d/%q/%q, want 7/k-main/m-bad", badLog.ChannelId, badLog.RequestAPIKeyName, badLog.ActualModelName)
	}
}

// TestChannelKey_logsUnsavedFormChannel 验证未保存的表单渠道照写日志: 主键取 0, 名称用表单名。
func TestChannelKey_logsUnsavedFormChannel(t *testing.T) {
	setupRelayLogTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicMessageBody()))
	}))
	defer server.Close()

	channel := keyTestChannel(server.URL)
	channel.ID = 0
	channel.Name = ""
	TestChannelKey(context.Background(), channel, "sk-test", "k-form", []string{"m-test"}, nil)

	logs := flushAndLoad(t)
	if len(logs) != 1 {
		t.Fatalf("expected 1 persisted log, got %d", len(logs))
	}
	entry := logs[0]
	if entry.ChannelId != 0 || entry.ChannelName != "" {
		t.Errorf("channel = %d/%q, want 0/empty for unsaved form channel", entry.ChannelId, entry.ChannelName)
	}
	if entry.ClientName != keyTestClientName || entry.RequestAPIKeyName != "k-form" {
		t.Errorf("client/key name = %q/%q, want %q/k-form", entry.ClientName, entry.RequestAPIKeyName, keyTestClientName)
	}
}

// 探测必须关掉思考: 实测一次探测 71 个输出 token 里 65 个是 reasoning,
// 不加这个参数等于拿真实额度换一段没人看的推理过程。
func TestChannelKey_sendsReasoningEffortNone(t *testing.T) {
	setupRelayLogTest(t)
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(chatCompletionBody()))
	}))
	defer server.Close()

	channel := keyTestChannel(server.URL)
	results := TestChannelKey(context.Background(), channel, "sk-test", "k", []string{"m"}, nil)
	if len(results) != 1 || !results[0].Success {
		t.Fatalf("results = %+v, want one success", results)
	}
	if len(bodies) == 0 {
		t.Fatal("upstream saw no request")
	}
	if !strings.Contains(bodies[0], `"reasoning_effort":"none"`) {
		t.Fatalf("request body = %s, want reasoning_effort:none", bodies[0])
	}
}

// 不认这个参数的上游会直接 400: 必须去掉参数重发一次并成功,
// 否则每次探测都白白背一次失败, 三轮之后好成员就被判死了。
func TestChannelKey_retriesWithoutReasoningEffort(t *testing.T) {
	setupRelayLogTest(t)
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		if strings.Contains(string(raw), "reasoning_effort") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unsupported parameter: reasoning_effort"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(chatCompletionBody()))
	}))
	defer server.Close()

	channel := keyTestChannel(server.URL)
	channel.ID = 4242
	t.Cleanup(func() { probeReasoningRejected.Delete(channel.ID) })

	results := TestChannelKey(context.Background(), channel, "sk-test", "k", []string{"m"}, nil)
	if len(results) != 1 || !results[0].Success {
		t.Fatalf("results = %+v, want success after dropping the parameter", results)
	}
	if len(bodies) != 2 {
		t.Fatalf("upstream saw %d requests, want 2 (with effort, then without)", len(bodies))
	}
	if !strings.Contains(bodies[0], `"reasoning_effort":"none"`) || strings.Contains(bodies[1], "reasoning_effort") {
		t.Fatalf("bodies = %v, want first with effort and retry without", bodies)
	}
	if _, rejected := probeReasoningRejected.Load(channel.ID); !rejected {
		t.Fatal("channel not remembered as reasoning-unsupported")
	}
}

// 只有点名 reasoning/thinking 的 4xx 才算"不认关思考参数";
// 别的 400(比如 max_tokens 越界)不能触发重发, 否则会把真正的失败藏起来。
func TestProbeRejectedReasoning_classification(t *testing.T) {
	cases := []struct {
		message string
		want    bool
	}{
		{"upstream 400 Bad Request: {\"error\":{\"message\":\"unsupported parameter: reasoning_effort\"}}", true},
		{"upstream 422: unknown parameter thinking", true},
		{"upstream 400 Bad Request: invalid max_tokens", false},
		{"upstream 401 Unauthorized: reasoning budget exceeded", false},
		{"upstream 503 upstream error", false},
	}
	for _, item := range cases {
		if got := probeRejectedReasoning(errors.New(item.message)); got != item.want {
			t.Errorf("probeRejectedReasoning(%q) = %v, want %v", item.message, got, item.want)
		}
	}
	if probeRejectedReasoning(nil) {
		t.Error("probeRejectedReasoning(nil) = true, want false")
	}
}
