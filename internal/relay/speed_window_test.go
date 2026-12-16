package relay

import "testing"

// TestSpeedGenerationMs 验证输出速度耗时的生成窗口口径:
// 流式扣首字等待; 非流式或首字未知用总耗时; 生成窗口不足总耗时 10% 退回总耗时防止虚高。
func TestSpeedGenerationMs(t *testing.T) {
	cases := []struct {
		name       string
		durationMs int64
		firstMs    int64
		streaming  bool
		want       int64
	}{
		{"streaming subtracts first token", 5000, 2000, true, 3000},
		{"non-streaming keeps total", 5000, 0, false, 5000},
		{"streaming without first token keeps total", 5000, 0, true, 5000},
		{"buffered stream falls back to total", 1000, 950, true, 1000},
		{"tiny generation window falls back to total", 1000, 920, true, 1000},
		{"exactly 10 percent generation window kept", 1000, 900, true, 100},
	}
	for _, c := range cases {
		got := speedGenerationMs(c.durationMs, c.firstMs, c.streaming)
		if got != c.want {
			t.Errorf("%s: speedGenerationMs(%d, %d, %v) = %d, want %d", c.name, c.durationMs, c.firstMs, c.streaming, got, c.want)
		}
	}
}
