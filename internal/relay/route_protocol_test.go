package relay

import (
	"net/http"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

// TestBuildOutbound_systemOne 验证 System One 授权的出站构造: 同协议判为直通, 地址落到
// /v1/systemone(直通前的占位请求能带出地址与认证), 而缺该协议位的授权直接报错而不是回退到对话协议。
func TestBuildOutbound_systemOne(t *testing.T) {
	channel := model.Channel{ChannelConfig: model.ChannelConfig{BaseURL: "https://api.typesafe.ai"}}
	channel.ID = 1
	key := model.ChannelKey{ChannelKeyConfig: model.ChannelKeyConfig{Key: "sk-test"}}
	grant := model.ChannelGrant{Protocols: model.ProtocolTypeSafeSystemOne}
	grant.ID = 1

	outbound, protocol, passthrough, err := buildOutbound(channel, grant, key, model.ProtocolTypeSafeSystemOne)
	if err != nil {
		t.Fatalf("buildOutbound() error = %v", err)
	}
	if !passthrough || protocol != model.ProtocolTypeSafeSystemOne {
		t.Fatalf("buildOutbound() = protocol %d, passthrough %v; 期望同协议直通", protocol, passthrough)
	}
	if got := outbound.APIFormat(); got != llm.APIFormatTypeSafeSystemOne {
		t.Fatalf("outbound.APIFormat() = %v, 期望 %v", got, llm.APIFormatTypeSafeSystemOne)
	}

	raw := &httpclient.Request{Method: http.MethodPost, Headers: http.Header{}, Body: []byte(`{"model":"jev-latest"}`)}
	request, err := buildPassthroughRequest(llm.APIFormatTypeSafeSystemOne, raw, channel, outbound, "jev-latest")
	if err != nil {
		t.Fatalf("buildPassthroughRequest() error = %v", err)
	}
	if request.URL != "https://api.typesafe.ai/v1/systemone" {
		t.Fatalf("透传地址 = %q, 期望 https://api.typesafe.ai/v1/systemone", request.URL)
	}

	// 渠道填了 System One 路径时按"地址 + 路径"原样拼接, 地址侧不再自动补 /v1。
	customPath := channel
	customPath.TypeSafeSystemOnePath = "/v1/decisions"
	customOutbound, _, _, err := buildOutbound(customPath, grant, key, model.ProtocolTypeSafeSystemOne)
	if err != nil {
		t.Fatalf("buildOutbound(自定义路径) error = %v", err)
	}
	customRequest, err := buildPassthroughRequest(llm.APIFormatTypeSafeSystemOne, raw, customPath, customOutbound, "jev-latest")
	if err != nil {
		t.Fatalf("buildPassthroughRequest(自定义路径) error = %v", err)
	}
	if customRequest.URL != "https://api.typesafe.ai/v1/decisions" {
		t.Fatalf("自定义路径透传地址 = %q, 期望 https://api.typesafe.ai/v1/decisions", customRequest.URL)
	}

	talkOnly := model.ChannelGrant{Protocols: model.ProtocolOpenAIChatCompletion}
	if _, _, _, err := buildOutbound(channel, talkOnly, key, model.ProtocolTypeSafeSystemOne); err == nil {
		t.Fatal("授权缺 systemone 位时 buildOutbound() 应报错, 不应回退到对话协议")
	}
}

// TestPickGroupItem_protocolFilter 验证选路按客户端协议过滤成员: System One 只落到同协议成员,
// 对话协议可以落到任一对话协议位的成员(转换器负责跨协议)。混组下若不过滤, 每轮都会先撞一个
// 服务不了的成员, 白记一次失败并可能把它推进冷却。
func TestPickGroupItem_protocolFilter(t *testing.T) {
	initCursorTestDB(t)
	chatGrants := seedCursorChannel(t, 1, 1, 1)
	systemOneGrants := seedCursorGrants(t, 1, 2, 1)
	if err := db.GetDB().Model(&model.ChannelGrant{}).
		Where("id = ?", systemOneGrants[0]).
		Update("protocols", model.ProtocolTypeSafeSystemOne).Error; err != nil {
		t.Fatalf("update grant protocols: %v", err)
	}
	group := seedCursorGroup(t, 301, "protocol-filter-g", model.GroupModeFailover, append(chatGrants, systemOneGrants...))

	ResetRouteState(group.ID)
	if item := pickGroupItem(group, &routeWalk{}, model.ProtocolTypeSafeSystemOne); item.ChannelGrantID != systemOneGrants[0] {
		t.Fatalf("systemone 请求选中授权 %d, 期望 %d", item.ChannelGrantID, systemOneGrants[0])
	}

	ResetRouteState(group.ID)
	if item := pickGroupItem(group, &routeWalk{}, model.ProtocolOpenAIChatCompletion); item.ChannelGrantID != chatGrants[0] {
		t.Fatalf("chat 请求选中授权 %d, 期望 %d", item.ChannelGrantID, chatGrants[0])
	}
}

// TestGrantServesProtocol 覆盖协议承接判定表, 含"协议位缺省放行"这条兜底。
func TestGrantServesProtocol(t *testing.T) {
	cases := []struct {
		name      string
		protocols model.Protocol
		want      model.Protocol
		ok        bool
	}{
		{name: "协议位缺省放行", protocols: 0, want: model.ProtocolTypeSafeSystemOne, ok: true},
		{name: "只有对话位不承接 systemone", protocols: model.ProtocolOpenAIChatCompletion, want: model.ProtocolTypeSafeSystemOne, ok: false},
		{name: "systemone 位命中", protocols: model.ProtocolTypeSafeSystemOne, want: model.ProtocolTypeSafeSystemOne, ok: true},
		{name: "对话协议可跨位承接", protocols: model.ProtocolAnthropicMessage, want: model.ProtocolOpenAIChatCompletion, ok: true},
		{name: "只有 systemone 位不承接对话", protocols: model.ProtocolTypeSafeSystemOne, want: model.ProtocolOpenAIChatCompletion, ok: false},
		{name: "多协议位取交集", protocols: model.ProtocolOpenAIChatCompletion | model.ProtocolTypeSafeSystemOne, want: model.ProtocolTypeSafeSystemOne, ok: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := grantServesProtocol(tc.protocols, tc.want); got != tc.ok {
				t.Fatalf("grantServesProtocol(%d, %d) = %v, want %v", tc.protocols, tc.want, got, tc.ok)
			}
		})
	}
}
