package call

import (
	"testing"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/config"
)

func TestRenderCallbackText(t *testing.T) {
	cb := config.Default().Callback
	tpe, _ := time.LoadLocation("Asia/Taipei")
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, tpe)
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, tpe) }
	tests := []struct {
		name string
		tpl  string
		at   time.Time
		want string
	}{
		{"today small hours", cb.Intro, at(1, 0, 41), "這是今天凌晨12點41分，Hermes打來的電話："},
		{"today on the hour", cb.Intro, at(1, 7, 0), "這是今天早上7點整，Hermes打來的電話："},
		{"yesterday evening", cb.Intro, time.Date(2026, 11, 30, 21, 5, 0, 0, tpe), "這是昨天晚上9點5分，Hermes打來的電話："},
		{"custom template", "{caller} 在 {hhmm}（{weekday}，{ago}）找你。", at(1, 8, 15), "Hermes 在 08:15（星期二，1 小時前）找你。"},
		{"noon", "{period}{time}", at(1, 12, 30), "中午12點30分"},
		{"afternoon", "{period}{time}", at(1, 15, 5), "下午3點5分"},
		{"empty template", "", at(1, 1, 0), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RenderCallbackText(tt.tpl, cb, "Hermes", tt.at, now); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
	// Older than yesterday uses the date; a UTC input is shown in the configured zone.
	older := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC) // 10:00 in Taipei
	if got := RenderCallbackText(cb.Intro, cb, "Hermes", older, now); got != "這是11月28日早上10點整，Hermes打來的電話：" {
		t.Fatalf("older: %q", got)
	}
}

func TestIsGoodbye(t *testing.T) {
	phrases := config.Default().AgentDefaults.GoodbyePhrases
	for text, want := range map[string]bool{
		"再見":     true,
		"好，再見。":  true,
		"Bye!":   true,
		"沒事了，掰掰": true,
		"我們再見面的時候再說這件事吧": false, // long sentence that merely contains 再見
		"明天天氣如何":         false,
	} {
		if got := isGoodbye(text, phrases); got != want {
			t.Errorf("isGoodbye(%q) = %v, want %v", text, got, want)
		}
	}
}
