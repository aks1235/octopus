package quota

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// withOpencodeUsageURL 把包内地址换成测试服务, 用完恢复。
// 不打真实上游: 额度接口要真 key, 而测试只关心解析与归一化。
func withOpencodeUsageURL(t *testing.T, url string) {
	t.Helper()
	previous := opencodeUsageURL
	opencodeUsageURL = url
	t.Cleanup(func() { opencodeUsageURL = previous })
}

// TestOpencodeFetchMapsWindows 验证三个窗口按 5h/周/月映射, 且百分比原样保留。
func TestOpencodeFetchMapsWindows(t *testing.T) {
	const body = `{
	  "usage": {
	    "rolling": {"status": "ok", "percent": 30, "resetsAt": "2026-11-21T15:00:00.000Z"},
	    "weekly":  {"status": "rate-limited", "percent": 100, "resetsAt": "2026-11-23T00:00:00.000Z"},
	    "monthly": {"status": "ok", "percent": 50, "resetsAt": "2026-12-01T00:00:00.000Z"}
	  }
	}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sk-opencode" {
			t.Errorf("Authorization = %q, want Bearer sk-opencode", got)
		}
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	withOpencodeUsageURL(t, server.URL)

	snapshot, err := OpencodeProvider{}.Fetch(context.Background(), server.Client(), Credential{APIKey: "sk-opencode"})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if len(snapshot.Windows) != 3 {
		t.Fatalf("windows = %d, want 3", len(snapshot.Windows))
	}
	want := []struct {
		key     WindowKey
		percent float64
		reset   time.Time
	}{
		{WindowFiveHour, 30, time.Date(2026, 11, 21, 15, 0, 0, 0, time.UTC)},
		{WindowWeekly, 100, time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)},
		{WindowMonthly, 50, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
	}
	for index, expected := range want {
		got := snapshot.Windows[index]
		if got.Key != expected.key {
			t.Errorf("window %d key = %q, want %q", index, got.Key, expected.key)
		}
		if got.Percent != expected.percent {
			t.Errorf("window %d percent = %v, want %v", index, got.Percent, expected.percent)
		}
		if got.ResetAt != expected.reset.Unix() {
			t.Errorf("window %d reset = %d, want %d", index, got.ResetAt, expected.reset.Unix())
		}
		// 接口不给绝对量, 两个字段必须留 0, 免得界面画出 "0/0" 之外的假数字。
		if got.Used != 0 || got.Total != 0 {
			t.Errorf("window %d used/total = %v/%v, want 0/0", index, got.Used, got.Total)
		}
	}
	if snapshot.PlanName != "" {
		t.Errorf("plan name = %q, want empty (upstream does not report the tier)", snapshot.PlanName)
	}
}

// TestOpencodeFetchSkipsMissingWindows 验证缺窗口不补空行, 且非法重置时刻只丢倒计时。
func TestOpencodeFetchSkipsMissingWindows(t *testing.T) {
	const body = `{"usage": {"rolling": {"status": "ok", "percent": 7, "resetsAt": "not-a-time"}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	withOpencodeUsageURL(t, server.URL)

	snapshot, err := OpencodeProvider{}.Fetch(context.Background(), server.Client(), Credential{APIKey: "k"})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if len(snapshot.Windows) != 1 {
		t.Fatalf("windows = %d, want 1", len(snapshot.Windows))
	}
	if snapshot.Windows[0].ResetAt != 0 {
		t.Errorf("reset = %d, want 0 for unparsable time", snapshot.Windows[0].ResetAt)
	}
}

// TestOpencodeFetchClampsPercent 验证越界百分比被夹到 0-100, 不让进度条画出负宽度。
func TestOpencodeFetchClampsPercent(t *testing.T) {
	const body = `{"usage": {"rolling": {"percent": 140}, "weekly": {"percent": -5}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	withOpencodeUsageURL(t, server.URL)

	snapshot, err := OpencodeProvider{}.Fetch(context.Background(), server.Client(), Credential{APIKey: "k"})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snapshot.Windows[0].Percent != 100 || snapshot.Windows[1].Percent != 0 {
		t.Fatalf("percents = %v/%v, want 100/0", snapshot.Windows[0].Percent, snapshot.Windows[1].Percent)
	}
}

// TestOpencodeFetchEntitlementError 验证 403 把上游说明带出来, 而不是只回一个状态码。
func TestOpencodeFetchEntitlementError(t *testing.T) {
	const body = `{"type":"error","error":{"type":"EntitlementError","message":"OpenCode Go subscription required."}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	withOpencodeUsageURL(t, server.URL)

	_, err := OpencodeProvider{}.Fetch(context.Background(), server.Client(), Credential{APIKey: "k"})
	if err == nil {
		t.Fatal("Fetch() error = nil, want entitlement error")
	}
	if !strings.Contains(err.Error(), "OpenCode Go subscription required") {
		t.Fatalf("error = %v, want upstream message included", err)
	}
}

// TestOpencodeFetchRejectsEmptyKey 验证没有 key 时不发请求。
func TestOpencodeFetchRejectsEmptyKey(t *testing.T) {
	if _, err := (OpencodeProvider{}).Fetch(context.Background(), http.DefaultClient, Credential{}); err == nil {
		t.Fatal("Fetch() error = nil, want api key required")
	}
}
