package op

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

// buildChatBody 拼一个 chat 请求体。padChars 控制首条 user 的长度, 用来把请求体推过增量阈值。
func buildChatBody(padChars int) string {
	pad := strings.Repeat("历", padChars)
	return fmt.Sprintf(`{"model":"grp-x","messages":[`+
		`{"role":"system","content":"sys"},`+
		`{"role":"user","content":"%s"},`+
		`{"role":"assistant","content":"第一轮回答"},`+
		`{"role":"user","content":"第二轮提问"},`+
		`{"role":"tool","tool_call_id":"c1","content":"工具结果"}`+
		`],"tools":[{"type":"function"}]}`, pad)
}

// decodeDelta 把落库内容解回消息数组, 避免断言依赖 json.Marshal 的具体空格式样。
func decodeDelta(t *testing.T, content string) []struct {
	Role    string `json:"role"`
	Content string `json:"content"`
} {
	t.Helper()
	var parsed struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Truncated *struct {
			Omitted int `json:"omitted"`
		} `json:"_truncated"`
	}
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		t.Fatalf("delta content is not valid json: %v\ncontent head: %.80s", err, content)
	}
	return parsed.Messages
}

// TestRelayLogRequestContent_deltaKeepsOnlyNewTurn 长请求只留最后一条 assistant 之后的消息:
// 历史(user+assistant)被丢弃, 本轮新增的 user/tool 保留, 且仍是合法 JSON。
func TestRelayLogRequestContent_deltaKeepsOnlyNewTurn(t *testing.T) {
	body := buildChatBody(20000) // 约 60KB, 超过增量阈值
	if len(body) < relayLogDeltaMinBytes {
		t.Fatalf("test body too small: %d", len(body))
	}

	content, kind, fingerprint := RelayLogRequestContent(body, model.RelayLogContentModeDelta)

	if kind != model.RelayLogContentKindDelta {
		t.Fatalf("kind = %q, want delta", kind)
	}
	if content == "" || len(content) >= len(body)/2 {
		t.Fatalf("delta content should be much smaller than body: body=%d content=%d", len(body), len(content))
	}
	messages := decodeDelta(t, content)
	if len(messages) != 2 || messages[0].Role != "user" || messages[1].Role != "tool" {
		t.Fatalf("delta messages = %+v, want [user tool]", messages)
	}
	if messages[0].Content != "第二轮提问" {
		t.Errorf("first delta message = %q, want 第二轮提问", messages[0].Content)
	}
	if fingerprint == "" {
		t.Error("fingerprint should be set for chat body")
	}
}

// TestRelayLogRequestContent_smallBodyKeepsFull 小请求不值得切分: 原样存全量, 形态标 full。
func TestRelayLogRequestContent_smallBodyKeepsFull(t *testing.T) {
	body := buildChatBody(10)
	content, kind, _ := RelayLogRequestContent(body, model.RelayLogContentModeDelta)
	if kind != model.RelayLogContentKindFull || content != body {
		t.Fatalf("kind/content = %q/%d, want full/full-body", kind, len(content))
	}
}

// TestRelayLogRequestContent_firstTurnKeepsFull 首轮请求没有 assistant, 全部消息都是本轮新增,
// 切分无从下手, 必须退回全量——否则会把用户唯一的输入也丢掉。
func TestRelayLogRequestContent_firstTurnKeepsFull(t *testing.T) {
	pad := strings.Repeat("历", 20000)
	body := fmt.Sprintf(`{"model":"grp-x","messages":[{"role":"system","content":"sys"},{"role":"user","content":"%s"}]}`, pad)

	content, kind, _ := RelayLogRequestContent(body, model.RelayLogContentModeDelta)
	if kind != model.RelayLogContentKindFull || content != body {
		t.Fatalf("kind = %q, want full; content len = %d", kind, len(content))
	}
}

// TestRelayLogRequestContent_malformedKeepsFull 畸形请求体/非 chat 结构一律退回全量,
// 保证最坏情况与改前完全一致。
func TestRelayLogRequestContent_malformedKeepsFull(t *testing.T) {
	for name, body := range map[string]string{
		"not-json":     `{not json`,
		"no-messages":  fmt.Sprintf(`{"input":"%s"}`, strings.Repeat("x", 40000)),
		"empty-object": `{}`,
	} {
		content, kind, fingerprint := RelayLogRequestContent(body, model.RelayLogContentModeDelta)
		if kind != model.RelayLogContentKindFull || content != body {
			t.Errorf("%s: kind = %q, content len = %d, want full/original", name, kind, len(content))
		}
		if fingerprint != "" {
			t.Errorf("%s: fingerprint = %q, want empty for non-chat body", name, fingerprint)
		}
	}
}

// TestRelayLogRequestContent_offDropsContent off 档不落任何正文, 只留元数据。
func TestRelayLogRequestContent_offDropsContent(t *testing.T) {
	content, kind, fingerprint := RelayLogRequestContent(buildChatBody(10), model.RelayLogContentModeOff)
	if content != "" || kind != "" || fingerprint != "" {
		t.Fatalf("off mode = %q/%q/%q, want all empty", content, kind, fingerprint)
	}
}

// TestRelayLogSessionFingerprint_stableAcrossTurns 同会话(首条 user 相同)的不同轮次必须得到同一指纹,
// 否则"展开前序"永远连不起来; 换了首条 user 就必须变。
func TestRelayLogSessionFingerprint_stableAcrossTurns(t *testing.T) {
	first := buildChatBody(10)
	second := strings.Replace(first, `{"role":"tool","tool_call_id":"c1","content":"工具结果"}`,
		`{"role":"assistant","content":"第二轮回答"},{"role":"user","content":"第三轮提问"}`, 1)

	fp1 := relayLogSessionFingerprint(first)
	fp2 := relayLogSessionFingerprint(second)
	if fp1 == "" || fp1 != fp2 {
		t.Fatalf("fingerprint not stable across turns: %q vs %q", fp1, fp2)
	}

	other := strings.Replace(first, "历历", "别别", 1)
	if fp1 == relayLogSessionFingerprint(other) {
		t.Fatal("fingerprint should change when the first user message changes")
	}
}

// TestRelayLogDeltaMessages_truncatesToTail 增量本身超预算时保留最近的若干条,
// 并把丢弃条数写进 _truncated, 而不是留下一个空数组。
func TestRelayLogDeltaMessages_truncatesToTail(t *testing.T) {
	big := strings.Repeat("x", 150*1024)
	body := fmt.Sprintf(`{"messages":[`+
		`{"role":"user","content":"首轮"},`+
		`{"role":"assistant","content":"答"},`+
		`{"role":"user","content":"%s"},`+
		`{"role":"user","content":"%s"},`+
		`{"role":"user","content":"%s"}]}`, big, big, big)

	content, ok := relayLogDeltaMessages(body)
	if !ok {
		t.Fatal("expected delta split to succeed")
	}
	messages := decodeDelta(t, content)
	if len(messages) < 1 || len(messages) >= 3 {
		t.Fatalf("kept %d messages, want tail subset of the 3 new ones", len(messages))
	}
	if !strings.Contains(content, `"_truncated"`) {
		t.Errorf("expected _truncated marker, got head: %.80s", content)
	}
	// 尾部保留语义: 最后一条(最新)必须还在。
	if messages[len(messages)-1].Content != big {
		t.Error("newest message should be kept")
	}
}

// TestRelayLogSessionPrev_returnsEarlierTurnsOfSameSession 前序只回同指纹、且不晚于当前条的那些:
// 会话内按时间升序, 不相干的会话与当前条自身都不出现。
func TestRelayLogSessionPrev_returnsEarlierTurnsOfSameSession(t *testing.T) {
	setupLogTestDB(t)
	now := time.Now().Unix()
	seedFlushedLogs(t, []model.RelayLog{
		{ID: 1, Time: now - 300, SessionFingerprint: "fp-a", RequestModelName: "grp-x", Status: "success", InputTokens: 10, OutputTokens: 5},
		{ID: 2, Time: now - 200, SessionFingerprint: "fp-a", RequestModelName: "grp-x", Status: "success", InputTokens: 20, OutputTokens: 6},
		{ID: 3, Time: now - 100, SessionFingerprint: "fp-a", RequestModelName: "grp-x", Status: "success", InputTokens: 30, OutputTokens: 7},
		{ID: 4, Time: now - 50, SessionFingerprint: "fp-b", RequestModelName: "grp-y", Status: "success", InputTokens: 40, OutputTokens: 8},
	})

	list, err := RelayLogSessionPrev(context.Background(), 3, 50)
	if err != nil {
		t.Fatalf("RelayLogSessionPrev() error = %v", err)
	}
	if len(list) != 2 || list[0].ID != 1 || list[1].ID != 2 {
		t.Fatalf("session prev = %+v, want ids [1 2] in ascending order", list)
	}
	if list[1].InputTokens != 20 || list[1].OutputTokens != 6 {
		t.Errorf("entry tokens = %d/%d, want 20/6", list[1].InputTokens, list[1].OutputTokens)
	}
}

// TestRelayLogSessionPrev_noFingerprintReturnsEmpty 非 chat 请求(无指纹)没有前序可言, 返回空而不是报错。
func TestRelayLogSessionPrev_noFingerprintReturnsEmpty(t *testing.T) {
	setupLogTestDB(t)
	seedFlushedLogs(t, []model.RelayLog{
		{ID: 11, Time: time.Now().Unix() - 10, SessionFingerprint: "", RequestModelName: "embed", Status: "success"},
	})

	list, err := RelayLogSessionPrev(context.Background(), 11, 50)
	if err != nil {
		t.Fatalf("RelayLogSessionPrev() error = %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("session prev = %+v, want empty", list)
	}
}
