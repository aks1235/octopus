package relay

import (
	"context"
	"net/http"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
)

// buildPassthroughRequest 的客户端 User-Agent 显式重建: 新库把 User-Agent 列入合并屏蔽头后,
// 客户端 UA 不再随 MergeInboundRequest 透传, 需按客户端原值显式设置;
// 渠道自定义 Header 里的 UA 优先于客户端 UA, 客户端未带 UA 时出站保持为空由库默认兜底。

// fakeOutbound 只提供 buildPassthroughRequest 所需的地址与认证, 其余协议方法均为桩,
// 不做任何真实转换。
type fakeOutbound struct{}

func (fakeOutbound) APIFormat() llm.APIFormat { return llm.APIFormatOpenAIChatCompletion }

func (fakeOutbound) TransformRequest(context.Context, *llm.Request) (*httpclient.Request, error) {
	return &httpclient.Request{
		Method:  http.MethodPost,
		URL:     "https://upstream.example/v1/chat/completions",
		Headers: http.Header{},
		Auth:    &httpclient.AuthConfig{Type: "bearer", APIKey: "channel-key"},
	}, nil
}

func (fakeOutbound) TransformResponse(context.Context, *httpclient.Response) (*llm.Response, error) {
	return nil, nil
}

func (fakeOutbound) TransformStream(context.Context, *httpclient.Request, streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	return nil, nil
}

func (fakeOutbound) TransformError(context.Context, *httpclient.Error) *llm.ResponseError {
	return nil
}

func (fakeOutbound) AggregateStreamChunks(context.Context, *httpclient.Request, []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return nil, llm.ResponseMeta{}, nil
}

var _ transformer.Outbound = fakeOutbound{}

func TestBuildPassthroughRequest_userAgentExplicit(t *testing.T) {
	raw := &httpclient.Request{
		Method:  http.MethodPost,
		URL:     "https://gw.example/v1/chat/completions",
		Headers: http.Header{"User-Agent": []string{"my-client/1.0"}, "Content-Type": []string{"application/json"}},
		Body:    []byte(`{"model":"m","messages":[]}`),
	}

	request, err := buildPassthroughRequest(llm.APIFormatOpenAIChatCompletion, raw, customHeaderChannel(), fakeOutbound{}, "m")
	if err != nil {
		t.Fatalf("buildPassthroughRequest() error = %v", err)
	}
	if got := request.Headers.Get("User-Agent"); got != "my-client/1.0" {
		t.Errorf("User-Agent = %q, want my-client/1.0 (explicit rebuild beats blocked merge)", got)
	}
}

func TestBuildPassthroughRequest_userAgentChannelOverrides(t *testing.T) {
	channel := customHeaderChannel(model.CustomHeader{HeaderKey: "User-Agent", HeaderValue: "vendor-agent/2.0"})
	raw := &httpclient.Request{
		Method:  http.MethodPost,
		URL:     "https://gw.example/v1/chat/completions",
		Headers: http.Header{"User-Agent": []string{"my-client/1.0"}, "Content-Type": []string{"application/json"}},
		Body:    []byte(`{"model":"m","messages":[]}`),
	}

	request, err := buildPassthroughRequest(llm.APIFormatOpenAIChatCompletion, raw, channel, fakeOutbound{}, "m")
	if err != nil {
		t.Fatalf("buildPassthroughRequest() error = %v", err)
	}
	if got := request.Headers.Get("User-Agent"); got != "vendor-agent/2.0" {
		t.Errorf("User-Agent = %q, want vendor-agent/2.0 (channel custom header wins)", got)
	}
}

func TestBuildPassthroughRequest_userAgentAbsentKeepsDefault(t *testing.T) {
	raw := &httpclient.Request{
		Method:  http.MethodPost,
		URL:     "https://gw.example/v1/chat/completions",
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"model":"m","messages":[]}`),
	}

	request, err := buildPassthroughRequest(llm.APIFormatOpenAIChatCompletion, raw, customHeaderChannel(), fakeOutbound{}, "m")
	if err != nil {
		t.Fatalf("buildPassthroughRequest() error = %v", err)
	}
	if got := request.Headers.Get("User-Agent"); got != "" {
		t.Errorf("User-Agent = %q, want empty (client sent none, lib default applies at transport layer)", got)
	}
}
