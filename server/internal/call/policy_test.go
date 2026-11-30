package call

import (
	"testing"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/config"
)

func TestInQuietHours(t *testing.T) {
	tpe, _ := time.LoadLocation("Asia/Taipei")
	at := func(h, m int) time.Time { return time.Date(2026, 11, 30, h, m, 0, 0, tpe) }
	overnight := config.QuietHours{Start: "23:00", End: "07:30", TZ: "Asia/Taipei"}
	daytime := config.QuietHours{Start: "13:00", End: "14:00", TZ: "Asia/Taipei"}
	tests := []struct {
		name string
		q    config.QuietHours
		now  time.Time
		want bool
	}{
		{"overnight before start", overnight, at(22, 59), false},
		{"overnight at start", overnight, at(23, 0), true},
		{"overnight after midnight", overnight, at(3, 0), true},
		{"overnight at end", overnight, at(7, 30), false},
		{"daytime inside", daytime, at(13, 30), true},
		{"daytime outside", daytime, at(14, 1), false},
		{"other zone converted", overnight, time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC), true}, // 00:00 in Taipei
		{"empty window", config.QuietHours{Start: "01:00", End: "01:00"}, at(1, 0), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := InQuietHours(tt.q, tt.now); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}
