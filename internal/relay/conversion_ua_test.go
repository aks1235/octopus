package relay

import (
	"context"
	"net/http"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/looplj/axonhub/llm/httpclient"
)

// conversionMiddleware 的客户端 User-Agent 重建: 新库把 User-Agent 列入合并屏蔽头,
// 跨协议转换后的出站请求不携带任何客户端请求头, 客户端 UA 需由中间件在出站请求上重建。
// 顺序约定: UA 重建先于 applyChannelConfig, 渠道自定义 Header 里的 UA 仍可覆盖客户端 UA;
// 客户端没有 UA 时出站请求保持为空, 由库在传输层补默认 UA, 不在中间件里伪造。

func TestConversionMiddleware_userAgentRebuild(t *testing.T) {
	m := &conversionMiddleware{channel: customHeaderChannel(), userAgent: "my-client/1.0"}
	request := &httpclient.Request{Headers: http.Header{}}

	if _, err := m.OnOutboundRawRequest(context.Background(), request); err != nil {
		t.Fatalf("OnOutboundRawRequest() error = %v", err)
	}
	if got := request.Headers.Get("User-Agent"); got != "my-client/1.0" {
		t.Errorf("User-Agent = %q, want my-client/1.0", got)
	}
}

func TestConversionMiddleware_userAgentChannelOverrides(t *testing.T) {
	channel := customHeaderChannel(model.CustomHeader{HeaderKey: "User-Agent", HeaderValue: "vendor-agent/2.0"})
	m := &conversionMiddleware{channel: channel, userAgent: "my-client/1.0"}
	request := &httpclient.Request{Headers: http.Header{}}

	if _, err := m.OnOutboundRawRequest(context.Background(), request); err != nil {
		t.Fatalf("OnOutboundRawRequest() error = %v", err)
	}
	if got := request.Headers.Get("User-Agent"); got != "vendor-agent/2.0" {
		t.Errorf("User-Agent = %q, want vendor-agent/2.0 (channel custom header wins)", got)
	}
}

func TestConversionMiddleware_userAgentEmptyKeepsAbsent(t *testing.T) {
	m := &conversionMiddleware{channel: customHeaderChannel(), userAgent: ""}
	request := &httpclient.Request{Headers: http.Header{}}

	if _, err := m.OnOutboundRawRequest(context.Background(), request); err != nil {
		t.Fatalf("OnOutboundRawRequest() error = %v", err)
	}
	if got := request.Headers.Get("User-Agent"); got != "" {
		t.Errorf("User-Agent = %q, want empty (client sent none, lib default applies at transport layer)", got)
	}
}
