package relay

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
)

// TestForward_rejectsGroupWithoutHealthyMember 验证分组存在但无可用成员时请求立刻拒绝:
// 与分组不存在同样返回 400 model not found, 不再进入等待循环挂到客户端超时。
func TestForward_rejectsGroupWithoutHealthyMember(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "relay-unhealthy.db"), false); err != nil {
		t.Fatalf("InitDB() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := db.GetDB().Create(&model.Channel{ID: 1, ChannelConfig: model.ChannelConfig{
		Name: "c1", BaseURL: "http://127.0.0.1:1", OpenAIChatCompletionPath: "/v1/chat/completions",
	}}).Error; err != nil {
		t.Fatalf("create channel: %v", err)
	}
	if err := db.GetDB().Create(&model.ChannelKey{
		ID: 1, ChannelID: 1, ChannelKeyConfig: model.ChannelKeyConfig{Name: "k1", Key: "sk-1"},
	}).Error; err != nil {
		t.Fatalf("create channel key: %v", err)
	}
	// 凭据停用: 成员不可用, 分组全员无可用成员(卡片口径 0/1)。
	if err := db.GetDB().Model(&model.ChannelKey{}).Where("id = ?", 1).Update("enabled", false).Error; err != nil {
		t.Fatalf("disable channel key: %v", err)
	}
	if err := db.GetDB().Create(&model.ChannelModel{ID: 1, ChannelID: 1, Name: "m1"}).Error; err != nil {
		t.Fatalf("create channel model: %v", err)
	}
	if err := db.GetDB().Create(&model.ChannelGrant{
		ID: 1, ChannelModelID: 1, ChannelKeyID: 1, Protocols: model.ProtocolOpenAIChatCompletion,
	}).Error; err != nil {
		t.Fatalf("create channel grant: %v", err)
	}
	if err := db.GetDB().Create(&model.Group{
		ID: 1, Name: "g-unhealthy", Mode: model.GroupModeFailover,
		RelayConfig: model.DefaultGroupRelayConfig(),
		Items:       []model.GroupItem{{GroupID: 1, ChannelGrantID: 1, Priority: 1}},
	}).Error; err != nil {
		t.Fatalf("create group: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("InitCache() error = %v", err)
	}
	ResetRouteState(1)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/relay", Forward(llm.APIFormatOpenAIChatCompletion))

	recorder := httptest.NewRecorder()
	body := `{"model":"g-unhealthy","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	request := httptest.NewRequest(http.MethodPost, "/relay", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")

	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(recorder, request)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("请求没有立刻被拒绝, 仍停在等待循环")
	}
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "model not found") {
		t.Fatalf("body = %s, want contains model not found", recorder.Body.String())
	}
}
